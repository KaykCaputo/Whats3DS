//go:build wasip1

package main

import (
	"bytes"
	"context"
	"errors"
	"image"
	"net/http"
	"unsafe"

	"go.mau.fi/whatsmeow"

	"whats3ds/internal/inbox"
	"whats3ds/internal/whatsapp"
)

//go:wasmimport ctr viewer
func nativeViewer(pixels *byte, size, width, height uint32) uint32

//go:wasmimport ctr decodejpeg
func nativeDecodeJPEG(src *byte, length uint32) uint32

//go:wasmimport ctr thumbnailjpeg
func nativeJPEGPreview(src *byte, size uint32, dst *byte) uint32

//go:wasmimport ctr stickerframe
func nativeStickerFrame(src *byte, size uint32, dst *byte, width, height uint32) uint32

func decodeConsoleStickerFrame(data []byte, dst *image.NRGBA) error {
	if nativeStickerFrame(unsafe.SliceData(data), uint32(len(data)), unsafe.SliceData(dst.Pix),
		uint32(dst.Rect.Dx()), uint32(dst.Rect.Dy())) == 0 {
		return errors.New("cannot decode WebP frame")
	}
	return nil
}

func consolePreview(dst, data []byte, maxSide int, sticker bool) ([]byte, error) {
	if len(dst) == inbox.PreviewBytes && bytes.HasPrefix(data, []byte{0xff, 0xd8}) {
		if nativeJPEGPreview(unsafe.SliceData(data), uint32(len(data)), unsafe.SliceData(dst)) != 0 {
			return dst, nil
		}
		return nil, errors.New("cannot decode JPEG thumbnail")
	}
	if sticker {
		return inbox.StickerPreviewWithDecoder(dst, data, maxSide, decodeConsoleStickerFrame)
	}
	return inbox.PreviewInto(dst, data, maxSide)
}

func compactConsolePreview(dst, data []byte, maxSide int, sticker bool) ([]byte, error) {
	if bytes.HasPrefix(data, []byte{0xff, 0xd8}) {
		return consolePreview(dst, data, maxSide, sticker)
	}
	// A bounded PNG or WebP preview can also fit between history batches.
	if len(data) > 64<<10 {
		return nil, errors.New("thumbnail needs an idle history budget")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width > 192 || cfg.Height > 192 {
		return nil, errors.New("thumbnail needs an idle history budget")
	}
	return consolePreview(dst, data, min(maxSide, 192), sticker)
}

//go:wasmimport ctr decodepng
func nativeDecodePNG(src *byte, length uint32) uint32

func decodeOriginalPhoto(ctx context.Context, data []byte, pixelLimit int) (inbox.ViewerImage, error) {
	if err := ctx.Err(); err != nil {
		return inbox.ViewerImage{}, err
	}
	var size uint32
	switch {
	case bytes.HasPrefix(data, []byte{0xff, 0xd8}):
		size = nativeDecodeJPEG(unsafe.SliceData(data), uint32(len(data)))
		if size == 0 {
			return inbox.ViewerImage{}, errors.New("could not decode JPEG in native memory")
		}
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		size = nativeDecodePNG(unsafe.SliceData(data), uint32(len(data)))
		if size == 0 {
			return inbox.DecodeViewer(ctx, data, pixelLimit)
		}
	default:
		return inbox.DecodeViewer(ctx, data, pixelLimit)
	}
	return inbox.ViewerImage{Width: int(size >> 16), Height: int(size & 0xffff), Displayed: true}, nil
}

func openConsolePhoto(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, lowMemory bool) (inbox.ViewerImage, error) {
	if nativeMediaFile(mediaOpen, nil, 0, 0) != 0 {
		return whatsapp.OpenPhoto(ctx, c, s, key, lowMemory, decodeOriginalPhoto)
	}
	defer nativeMediaFile(mediaDiscard, nil, 0, 0)
	file := &mediaFile{ctx: ctx}
	err := whatsapp.DownloadPhotoToFile(ctx, c, s, key, file)
	if errors.Is(err, whatsapp.ErrPhotoLegacySource) {
		return whatsapp.OpenPhoto(ctx, c, s, key, lowMemory, decodeOriginalPhoto)
	}
	pixelLimit := 2 * 1024 * 1024
	if lowMemory {
		pixelLimit = 640 * 640
	}
	if err == nil {
		if err := ctx.Err(); err != nil {
			return inbox.ViewerImage{}, err
		}
		switch size := nativeMediaFile(mediaDisplayPhoto, nil, 0, 0); size {
		case 0:
			err = whatsapp.ErrPhotoDecode
		case ^uint32(0):
			if file.size > 512<<10 && lowMemory {
				err = whatsapp.ErrPhotoDecode
				break
			}
			data := make([]byte, file.size)
			_, readErr := file.ReadAt(data, 0)
			if readErr == nil {
				img, decodeErr := decodeOriginalPhoto(ctx, data, pixelLimit)
				clear(data)
				if decodeErr == nil {
					return img, nil
				}
			} else {
				clear(data)
			}
			err = whatsapp.ErrPhotoDecode
		default:
			return inbox.ViewerImage{Width: int(size >> 16), Height: int(size & 0xffff), Displayed: true}, nil
		}
	}
	return whatsapp.PhotoPreview(ctx, s, key, pixelLimit, decodeOriginalPhoto, err)
}

//go:wasmimport ctr savephoto
func nativeSavePhoto(src *byte, length, format uint32) uint32

func saveOriginalPhoto(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey) string {
	data, err := whatsapp.DownloadOriginalPhoto(ctx, c, s, key)
	if err != nil {
		return photoStatus(err, false)
	}
	defer clear(data)
	if ctx.Err() != nil {
		return "Save cancelled"
	}
	var format uint32
	switch http.DetectContentType(data) {
	case "image/jpeg":
		format = 1
	case "image/png":
		format = 2
	case "image/webp":
		format = 3
	default:
		return "Unsupported photo format"
	}
	if nativeSavePhoto(unsafe.SliceData(data), uint32(len(data)), format) == 0 {
		return "Could not write photo to the SD card"
	}
	return "Saved to /3ds/whats3ds/photos"
}

type viewerRequest struct {
	ctx      context.Context
	key      inbox.MediaKey
	save     bool
	video    bool
	download bool
}

type viewerResult struct {
	ctx        context.Context
	image      inbox.ViewerImage
	err        error
	saveStatus string
}

type photoViewer struct {
	video, verified, exportOnly bool
	state                       uint8
	target                      inbox.MediaKey
	ctx                         context.Context
	cancel                      context.CancelFunc
	queued                      bool
	previewShown                bool
	finished                    bool
	saving                      bool
	status                      string
}

func (v *photoViewer) open(parent context.Context, key inbox.MediaKey, preview inbox.ViewerImage) {
	v.ctx, v.cancel = context.WithCancel(parent)
	v.target = key
	v.status = "Loading photo..."
	if len(preview.Pixels) != 0 {
		v.previewShown = nativeViewer(unsafe.SliceData(preview.Pixels), uint32(len(preview.Pixels)), uint32(preview.Width), uint32(preview.Height)) != 0
		clear(preview.Pixels)
		if v.previewShown {
			v.status = "Preview. Waiting for original..."
		}
	}
}

func (v *photoViewer) close() {
	if v.ctx == nil {
		return
	}
	v.cancel()
	if v.video {
		videoFile(mediaDiscard)
	}
	nativeViewer(nil, 0, 0, 0)
	*v = photoViewer{}
}

func (v *photoViewer) receive(result viewerResult) {
	pixels := result.image.Pixels
	defer clear(pixels)
	if v.ctx != result.ctx {
		return
	}
	if result.saveStatus != "" {
		v.saving = false
		v.status = result.saveStatus
		return
	}
	v.finished = true
	if v.video {
		if result.err != nil {
			v.status = videoError(result.err)
			return
		}
		v.verified = true
		v.status = ""
		v.playback(true)
		return
	}
	if result.image.Displayed {
		v.status = ""
		if result.image.Preview {
			v.status = photoStatus(result.err, true)
		}
		return
	}
	if len(pixels) == 0 || result.image.Preview && v.previewShown {
		v.status = photoStatus(result.err, v.previewShown)
		return
	}
	if nativeViewer(unsafe.SliceData(pixels), uint32(len(pixels)), uint32(result.image.Width), uint32(result.image.Height)) == 0 {
		v.status = "Display memory unavailable"
	} else if result.image.Preview {
		v.status = photoStatus(result.err, true)
	} else {
		v.status = ""
	}
}

func photoStatus(err error, preview bool) string {
	var response whatsmeow.DownloadHTTPError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "Download timed out. Try again."
	case errors.Is(err, whatsapp.ErrPhotoDecode):
		if preview {
			return "Preview shown. You can save the original to SD."
		}
		return "Original can't be displayed. Try Save to SD."
	case errors.Is(err, whatsapp.ErrPhotoTooLarge):
		return "Original exceeds the 3DS size limit"
	case errors.Is(err, whatsmeow.ErrNoURLPresent), errors.Is(err, whatsapp.ErrNoPhoto):
		if preview {
			return "Original missing. Ask for a resend."
		}
		return "Photo missing. Ask for a resend."
	case errors.As(err, &response) && response.Response.StatusCode == 404:
		return "Original missing. Ask for a resend."
	case errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410):
		return "Photo expired. Ask for a resend."
	case errors.Is(err, whatsmeow.ErrInvalidMediaSHA256),
		errors.Is(err, whatsmeow.ErrInvalidMediaEncSHA256),
		errors.Is(err, whatsmeow.ErrInvalidMediaHMAC):
		return "Could not verify the original"
	default:
		return "Download failed. Try again."
	}
}
