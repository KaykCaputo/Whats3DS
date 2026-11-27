package inbox

import (
	"bytes"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
)

const AvatarSide = 40

func Thumbnail(data []byte) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 640 || cfg.Height > 640 {
		return nil, errors.New("avatar dimensions exceed memory limit")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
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
