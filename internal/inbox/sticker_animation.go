package inbox

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"runtime"
	"time"
)

const MaxStickerAnimationFrames = 24

type StickerFrame struct {
	Pixels []byte
	Delay  time.Duration
}

func stickerUint24(data []byte) int {
	return int(data[0]) | int(data[1])<<8 | int(data[2])<<16
}

// DecodeStickerAnimation composites WebP frame rectangles on a screen-sized
// canvas. It keeps a bounded set of frames across the full animation.
func DecodeStickerAnimation(ctx context.Context, data []byte) ([]StickerFrame, error) {
	return DecodeStickerAnimationWithBudget(ctx, data, MaxStickerAnimationFrames, MaxPreviewSourceSide)
}

var ErrStickerAnimationBudget = errors.New("sticker animation frame exceeds decode budget")

// DecodeStickerAnimationWithBudget bounds both retained frames and the
// dimensions allocated by the WebP decoder for each source frame.
func DecodeStickerAnimationWithBudget(ctx context.Context, data []byte, frameLimit, maxFrameSide int) ([]StickerFrame, error) {
	return DecodeStickerAnimationWithDecoder(ctx, data, frameLimit, maxFrameSide, nil)
}

// StickerFrameDecoder scales a still WebP into a rectangular RGBA destination.
type StickerFrameDecoder func(data []byte, dst *image.NRGBA) error

func DecodeStickerAnimationWithDecoder(ctx context.Context, data []byte, frameLimit, maxFrameSide int, decode StickerFrameDecoder) ([]StickerFrame, error) {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil, errors.New("expected animated WebP")
	}
	frameLimit = max(2, min(frameLimit, MaxStickerAnimationFrames))
	var sourceW, sourceH int
	var chunks [][]byte
	for pos := 12; pos <= len(data)-8; {
		size := int(binary.LittleEndian.Uint32(data[pos+4:]))
		if size < 0 || size > len(data)-pos-8 {
			return nil, errors.New("truncated sticker")
		}
		chunk := data[pos+8 : pos+8+size]
		switch string(data[pos : pos+4]) {
		case "VP8X":
			if len(chunk) == 10 {
				sourceW, sourceH = stickerUint24(chunk[4:])+1, stickerUint24(chunk[7:])+1
			}
		case "ANMF":
			if len(chunk) < 24 || len(chunks) >= 512 {
				return nil, errors.New("sticker frame limit")
			}
			if stickerUint24(chunk[6:])+1 > maxFrameSide || stickerUint24(chunk[9:])+1 > maxFrameSide {
				return nil, ErrStickerAnimationBudget
			}
			chunks = append(chunks, chunk)
		}
		pos += 8 + size + size&1
	}
	if len(chunks) < 2 || sourceW < 1 || sourceH < 1 || sourceW > MaxPreviewSourceSide || sourceH > MaxPreviewSourceSide {
		return nil, errors.New("unsupported sticker animation")
	}
	width := max(1, PreviewSide*sourceW/max(sourceW, sourceH))
	height := max(1, PreviewSide*sourceH/max(sourceW, sourceH))
	offset := image.Pt((PreviewSide-width)/2, (PreviewSide-height)/2)
	canvas := image.NewNRGBA(image.Rect(0, 0, PreviewSide, PreviewSide))
	tile := image.NewNRGBA(canvas.Bounds())
	frames := make([]StickerFrame, 0, min(len(chunks), frameLimit))
	count := min(len(chunks), frameLimit)
	var still []byte
	for i, frame := range chunks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		x, y := 2*stickerUint24(frame), 2*stickerUint24(frame[3:])
		w, h := stickerUint24(frame[6:])+1, stickerUint24(frame[9:])+1
		if x+w > sourceW || y+h > sourceH {
			return nil, errors.New("sticker frame outside canvas")
		}
		rect := image.Rect((x*width+sourceW-1)/sourceW, (y*height+sourceH-1)/sourceH,
			((x+w)*width+sourceW-1)/sourceW, ((y+h)*height+sourceH-1)/sourceH).Add(offset)
		still = stickerFrameWebP(still, frame)
		cfg, _, err := image.DecodeConfig(bytes.NewReader(still))
		if err != nil || cfg.Width != w || cfg.Height != h {
			return nil, errors.New("invalid sticker frame dimensions")
		}
		if !rect.Empty() {
			if decode != nil {
				if err := decode(still, tile.SubImage(rect).(*image.NRGBA)); err != nil {
					return nil, err
				}
			} else {
				img, _, err := image.Decode(bytes.NewReader(still))
				if err != nil {
					return nil, err
				}
				b := img.Bounds()
				for py := rect.Min.Y; py < rect.Max.Y; py++ {
					for px := rect.Min.X; px < rect.Max.X; px++ {
						sx := (px-offset.X)*sourceW/width - x
						sy := (py-offset.Y)*sourceH/height - y
						tile.Set(px, py, img.At(b.Min.X+sx, b.Min.Y+sy))
					}
				}
			}
		}
		op := draw.Over
		if frame[15]&2 != 0 {
			op = draw.Src
		}
		draw.Draw(canvas, rect, tile, rect.Min, op)
		if i == 0 || i*count/len(chunks) != (i-1)*count/len(chunks) {
			frames = append(frames, StickerFrame{Pixels: bytes.Clone(canvas.Pix)})
		}
		frames[len(frames)-1].Delay += time.Duration(max(20, stickerUint24(frame[12:]))) * time.Millisecond
		if frame[15]&1 != 0 {
			draw.Draw(canvas, rect, image.NewUniform(color.Transparent), image.Point{}, draw.Src)
		}
		runtime.Gosched()
	}
	return frames, nil
}

func stickerFrameWebP(dst, frame []byte) []byte {
	chunks := frame[16:]
	header := 12
	if string(chunks[:4]) == "ALPH" {
		header += 18
	}
	size := header + len(chunks)
	if cap(dst) < size {
		dst = make([]byte, size)
	} else {
		dst = dst[:size]
		clear(dst[:header])
	}
	copy(dst, "RIFF")
	binary.LittleEndian.PutUint32(dst[4:], uint32(size-8))
	copy(dst[8:], "WEBP")
	if header > 12 {
		copy(dst[12:], "VP8X")
		dst[16], dst[20] = 10, 0x10
		copy(dst[24:30], frame[6:12])
	}
	copy(dst[header:], chunks)
	return dst
}
