package inbox

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"

	_ "golang.org/x/image/webp"
)

// StickerPreview displays the first frame of an animated WebP on a 3DS.
func StickerPreview(data []byte) ([]byte, error) {
	return StickerPreviewInto(make([]byte, PreviewBytes), data, MaxPreviewSourceSide)
}

// StickerPreviewInto decodes the first frame into a caller-owned buffer.
func StickerPreviewInto(dst, data []byte, maxSide int) ([]byte, error) {
	return StickerPreviewWithDecoder(dst, data, maxSide, nil)
}

func StickerPreviewWithDecoder(dst, data []byte, maxSide int, decode StickerFrameDecoder) ([]byte, error) {
	still := func(data []byte) ([]byte, error) {
		if decode == nil {
			return PreviewInto(dst, data, maxSide)
		}
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width < 1 || cfg.Height < 1 ||
			cfg.Width > maxSide || cfg.Height > maxSide || len(dst) != PreviewBytes {
			return nil, errors.New("invalid sticker preview dimensions")
		}
		longest := max(cfg.Width, cfg.Height)
		width := max(1, cfg.Width*PreviewSide/longest)
		height := max(1, cfg.Height*PreviewSide/longest)
		x, y := (PreviewSide-width)/2, (PreviewSide-height)/2
		clear(dst)
		tile := image.NRGBA{Pix: dst[y*PreviewSide*4+x*4:], Stride: PreviewSide * 4, Rect: image.Rect(0, 0, width, height)}
		if err := decode(data, &tile); err != nil {
			return nil, err
		}
		return dst, nil
	}
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return PreviewInto(dst, data, maxSide)
	}
	for pos := 12; pos <= len(data)-8; {
		size := binary.LittleEndian.Uint32(data[pos+4:])
		if uint64(size) > uint64(len(data)-pos-8) {
			break
		}
		frame := data[pos+8 : pos+8+int(size)]
		switch string(data[pos : pos+4]) {
		case "VP8 ", "VP8L":
			return still(data)
		case "ANMF":
			if len(frame) < 24 {
				break
			}
			// The frame header stores width and height minus one as 24-bit LE.
			w := int(frame[6]) | int(frame[7])<<8 | int(frame[8])<<16
			h := int(frame[9]) | int(frame[10])<<8 | int(frame[11])<<16
			if w >= maxSide || h >= maxSide {
				return nil, errors.New("sticker frame exceeds preview budget")
			}
			return still(stickerFrameWebP(nil, frame))
		}
		pos += 8 + int(size) + int(size&1)
	}
	return nil, errors.New("no decodable sticker frame")
}
