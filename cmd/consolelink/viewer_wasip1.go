//go:build wasip1

package main

import (
	"context"
	"errors"
	"time"
	"unsafe"

	"whats3ds/internal/inbox"
)

//go:wasmimport ctr viewer
func nativeViewer(pixels *byte, size, width, height uint32) uint32

//go:wasmimport ctr decodejpeg
func nativeDecodeJPEG(src *byte, length uint32, dst *byte, capacity uint32) uint32

func decodeOriginalPhoto(ctx context.Context, data []byte, pixelLimit int) (inbox.ViewerImage, error) {
	if len(data) < 2 || data[0] != 0xff || data[1] != 0xd8 {
		return inbox.DecodeViewer(ctx, data, pixelLimit)
	}
	if err := ctx.Err(); err != nil {
		return inbox.ViewerImage{}, err
	}
	pixels := make([]byte, inbox.ViewerWidth*inbox.ViewerHeight*4)
	size := nativeDecodeJPEG(unsafe.SliceData(data), uint32(len(data)), unsafe.SliceData(pixels), uint32(len(pixels)))
	if size == 0 {
		return inbox.ViewerImage{}, errors.New("original JPEG exceeds the decoder budget or is invalid")
	}
	width, height := int(size>>16), int(size&0xffff)
	return inbox.ViewerImage{Width: width, Height: height, Pixels: pixels[:width*height*4]}, nil
}

type viewerRequest struct {
	ctx context.Context
	key inbox.MediaKey
}

type viewerResult struct {
	ctx   context.Context
	image inbox.ViewerImage
	err   error
}

type photoViewer struct {
	target       inbox.MediaKey
	ctx          context.Context
	cancel       context.CancelFunc
	queued       bool
	previewShown bool
	finished     bool
	status       string
}

func (v *photoViewer) open(parent context.Context, key inbox.MediaKey, preview []byte) {
	v.ctx, v.cancel = context.WithTimeout(parent, 25*time.Second)
	v.target = key
	v.status = "Loading photo..."
	if image, err := inbox.ViewerFromPreview(preview); err == nil {
		v.previewShown = nativeViewer(unsafe.SliceData(image.Pixels), uint32(len(image.Pixels)), uint32(image.Width), uint32(image.Height)) != 0
		clear(image.Pixels)
		if v.previewShown {
			v.status = "Preview. Loading original..."
		}
	}
}

func (v *photoViewer) close() {
	if v.ctx == nil {
		return
	}
	v.cancel()
	nativeViewer(nil, 0, 0, 0)
	*v = photoViewer{}
}

func (v *photoViewer) receive(result viewerResult) {
	pixels := result.image.Pixels
	defer clear(pixels)
	if v.ctx != result.ctx {
		return
	}
	v.finished = true
	if result.err != nil || len(pixels) == 0 {
		if v.previewShown {
			v.status = "Preview only. Original unavailable."
			return
		}
		if errors.Is(result.err, context.DeadlineExceeded) {
			v.status = "Photo timed out. Try again."
			return
		}
		v.status = "No original or preview available"
		return
	}
	if nativeViewer(unsafe.SliceData(pixels), uint32(len(pixels)), uint32(result.image.Width), uint32(result.image.Height)) == 0 {
		v.status = "Display memory unavailable"
	} else if result.image.Preview {
		v.status = "Preview only. Original unavailable."
	} else {
		v.status = ""
	}
}
