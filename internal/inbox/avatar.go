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

func Thumbnail(data []byte) ([]byte, error) { return thumbnail(data, true) }
func Preview(data []byte) ([]byte, error)   { return thumbnail(data, false) }
func thumbnail(data []byte, crop bool) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	const maxSide = 640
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
		rgba := make([]byte, PreviewSide*PreviewSide*4)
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
				rgba[i], rgba[i+1], rgba[i+2], rgba[i+3] = c.R, c.G, c.B, c.A
			}
		}
		return rgba, nil
	}
	size := min(b.Dx(), b.Dy())
	x0 := b.Min.X + (b.Dx()-size)/2
	y0 := b.Min.Y + (b.Dy()-size)/2
	rgb := make([]byte, AvatarSide*AvatarSide*3)
	for y := 0; y < AvatarSide; y++ {
		for x := 0; x < AvatarSide; x++ {
			r, g, b, _ := img.At(x0+x*size/AvatarSide, y0+y*size/AvatarSide).RGBA()
			i := (y*AvatarSide + x) * 3
			rgb[i] = byte(r >> 8)
			rgb[i+1] = byte(g >> 8)
			rgb[i+2] = byte(b >> 8)
		}
	}
	return rgb, nil
}
