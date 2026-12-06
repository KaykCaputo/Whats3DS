package inbox

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
)

const AvatarSide = 40
const PreviewSide = 48
const PreviewBytes = PreviewSide * PreviewSide * 4
const MaxPreviewSourceSide = 640

func Thumbnail(data []byte) ([]byte, error) {
	return thumbnail(data, make([]byte, AvatarSide*AvatarSide*3), MaxPreviewSourceSide, true)
}

func Preview(data []byte) ([]byte, error) {
	return PreviewInto(make([]byte, PreviewBytes), data, MaxPreviewSourceSide)
}

// PreviewInto decodes into a caller-owned thumbnail buffer.
func PreviewInto(dst, data []byte, maxSide int) ([]byte, error) {
	if len(dst) != PreviewBytes {
		return nil, errors.New("invalid preview buffer size")
	}
	return thumbnail(data, dst, maxSide, false)
}

func thumbnail(data, dst []byte, maxSide int, crop bool) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxSide || cfg.Height > maxSide {
		return nil, errors.New("avatar dimensions exceed memory limit")
	}
	if format == "jpeg" && cfg.Width*cfg.Height > 128*128 && !sequentialJPEG(data) {
		return nil, errors.New("progressive JPEG exceeds thumbnail memory budget")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	if !crop {
		clear(dst)
		w, h := PreviewSide, PreviewSide
		if b.Dx() > b.Dy() {
			h = max(1, PreviewSide*b.Dy()/b.Dx())
		} else {
			w = max(1, PreviewSide*b.Dx()/b.Dy())
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				c := color.NRGBAModel.Convert(img.At(b.Min.X+(2*x+1)*b.Dx()/(2*w), b.Min.Y+(2*y+1)*b.Dy()/(2*h))).(color.NRGBA)
				i := ((y+(PreviewSide-h)/2)*PreviewSide + x + (PreviewSide-w)/2) * 4
				dst[i], dst[i+1], dst[i+2], dst[i+3] = c.R, c.G, c.B, c.A
			}
		}
		return dst, nil
	}
	size := min(b.Dx(), b.Dy())
	x0 := b.Min.X + (b.Dx()-size)/2
	y0 := b.Min.Y + (b.Dy()-size)/2
	for y := 0; y < AvatarSide; y++ {
		for x := 0; x < AvatarSide; x++ {
			r, g, b, _ := img.At(x0+x*size/AvatarSide, y0+y*size/AvatarSide).RGBA()
			i := (y*AvatarSide + x) * 3
			dst[i] = byte(r >> 8)
			dst[i+1] = byte(g >> 8)
			dst[i+2] = byte(b >> 8)
		}
	}
	return dst, nil
}
