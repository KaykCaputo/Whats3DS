package inbox

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
)

const ViewerWidth = 400
const ViewerHeight = 240
const viewerMaxPixels = 2 * 1024 * 1024
const viewerMaxSide = 1920

type ViewerImage struct {
	Width, Height int
	Pixels        []byte
	Preview       bool
	Displayed     bool
}

// DecodeViewer keeps only screen-sized pixels after decoding the bounded source.
func DecodeViewer(ctx context.Context, data []byte, maxPixels int) (ViewerImage, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return ViewerImage{}, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > viewerMaxSide ||
		cfg.Height > viewerMaxSide || cfg.Width*cfg.Height > min(viewerMaxPixels, maxPixels) {
		return ViewerImage{}, errors.New("photo exceeds viewer dimensions")
	}
	// Progressive JPEG keeps a full set of frequency coefficients per
	// component. A small compressed file can still need several MiB.
	if maxPixels < viewerMaxPixels && format == "jpeg" &&
		cfg.Width*cfg.Height > 128*128 && !sequentialJPEG(data) {
		return ViewerImage{}, errors.New("progressive JPEG exceeds viewer memory budget")
	}
	if err := ctx.Err(); err != nil {
		return ViewerImage{}, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return ViewerImage{}, err
	}
	bounds := img.Bounds()
	w, h := min(ViewerWidth, bounds.Dx()), min(ViewerHeight, bounds.Dy())
	if w*bounds.Dy() > h*bounds.Dx() {
		w = max(1, h*bounds.Dx()/bounds.Dy())
	} else {
		h = max(1, w*bounds.Dy()/bounds.Dx())
	}
	pixels := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		if err := ctx.Err(); err != nil {
			clear(pixels)
			return ViewerImage{}, err
		}
		for x := 0; x < w; x++ {
			sx := bounds.Min.X + (2*x+1)*bounds.Dx()/(2*w)
			sy := bounds.Min.Y + (2*y+1)*bounds.Dy()/(2*h)
			p := color.NRGBAModel.Convert(img.At(sx, sy)).(color.NRGBA)
			off := (y*w + x) * 4
			pixels[off], pixels[off+1], pixels[off+2], pixels[off+3] = p.R, p.G, p.B, p.A
		}
	}
	return ViewerImage{Width: w, Height: h, Pixels: pixels}, nil
}

// DecodeConfig has already validated the JPEG header. Walk marker segments
// up to the frame header without mistaking bytes in APP metadata for markers.
func sequentialJPEG(data []byte) bool {
	for pos := 2; pos < len(data) && data[pos] == 0xff; {
		for pos < len(data) && data[pos] == 0xff {
			pos++
		}
		if pos+2 >= len(data) {
			break
		}
		switch data[pos] {
		case 0xc0, 0xc1: // Sequential frame.
			return true
		case 0xc2, 0xda, 0xd9: // Progressive frame, scan or end of image.
			return false
		}
		size := int(data[pos+1])<<8 | int(data[pos+2])
		if size < 2 {
			break
		}
		pos += size + 1
	}
	return false
}

// ViewerFromPreview accepts the current RGBA cache and the original RGB
// cache. Transparent padding can be removed without changing photo proportions.
func ViewerFromPreview(data []byte) (ViewerImage, error) {
	switch len(data) {
	case AvatarSide * AvatarSide * 3:
		pixels := make([]byte, AvatarSide*AvatarSide*4)
		for i := range AvatarSide * AvatarSide {
			copy(pixels[i*4:i*4+3], data[i*3:i*3+3])
			pixels[i*4+3] = 255
		}
		return ViewerImage{Width: AvatarSide, Height: AvatarSide, Pixels: pixels, Preview: true}, nil
	case PreviewSide * PreviewSide * 4:
		left, top, right, bottom := PreviewSide, PreviewSide, 0, 0
		for y := range PreviewSide {
			for x := range PreviewSide {
				if data[(y*PreviewSide+x)*4+3] != 0 {
					left, top, right, bottom = min(left, x), min(top, y), max(right, x+1), max(bottom, y+1)
				}
			}
		}
		w, h := right-left, bottom-top
		if w <= 0 || h <= 0 {
			break
		}
		pixels := make([]byte, w*h*4)
		for y := range h {
			start := 4 * ((top+y)*PreviewSide + left)
			copy(pixels[y*w*4:(y+1)*w*4], data[start:start+w*4])
		}
		return ViewerImage{Width: w, Height: h, Pixels: pixels, Preview: true}, nil
	}
	return ViewerImage{}, errors.New("no usable photo preview")
}

func (s Store) ImageDescriptor(ctx context.Context, key MediaKey) ([]byte, bool, string, error) {
	return s.MediaDescriptor(ctx, key, 1)
}

func (s Store) MediaDescriptor(ctx context.Context, key MediaKey, kind int) ([]byte, bool, string, error) {
	var descriptor []byte
	var outgoing bool
	var sender string
	err := s.DB.QueryRowContext(ctx, `SELECT p.descriptor,m.outgoing,m.sender_jid FROM ui_messages m
LEFT JOIN ui_media p ON (p.account,p.jid,p.id)=(m.account,m.jid,m.id) AND p.kind=?
WHERE m.account=? AND m.jid=? AND m.id=?`,
		kind, s.Account, key.JID, key.ID).Scan(&descriptor, &outgoing, &sender)
	return descriptor, outgoing, sender, err
}
