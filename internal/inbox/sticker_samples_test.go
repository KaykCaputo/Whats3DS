package inbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"image"
	"testing"
)

//go:embed testdata/sticker_animated_512_a.webp
var animatedStickerSampleA []byte

//go:embed testdata/sticker_animated_512_b.webp
var animatedStickerSampleB []byte

//go:embed testdata/sticker_static_800.webp
var staticStickerSample800 []byte

func TestStickerSamplesRenderPreviews(t *testing.T) {
	samples := []struct {
		name     string
		data     []byte
		width    int
		height   int
		animated bool
	}{
		{name: "animated 512 A", data: animatedStickerSampleA, width: 512, height: 512, animated: true},
		{name: "animated 512 B", data: animatedStickerSampleB, width: 512, height: 512, animated: true},
		{name: "static 800", data: staticStickerSample800, width: 800, height: 800},
	}
	for _, sample := range samples {
		t.Run(sample.name, func(t *testing.T) {
			cfg, format, err := image.DecodeConfig(bytes.NewReader(sample.data))
			if err != nil {
				t.Fatalf("decode WebP config: %v", err)
			}
			if format != "webp" || cfg.Width != sample.width || cfg.Height != sample.height {
				t.Fatalf("unexpected sticker format or dimensions: %s %dx%d", format, cfg.Width, cfg.Height)
			}

			preview, err := StickerPreview(sample.data)
			if err != nil {
				t.Fatalf("render sticker preview: %v", err)
			}
			if len(preview) != PreviewBytes {
				t.Fatalf("preview has %d bytes, want %d", len(preview), PreviewBytes)
			}
			visible := 0
			for alpha := 3; alpha < len(preview); alpha += 4 {
				if preview[alpha] != 0 {
					visible++
				}
			}
			if visible == 0 {
				t.Fatal("preview is fully transparent")
			}

			if !sample.animated {
				return
			}
			if _, err := DecodeStickerAnimationWithBudget(t.Context(), sample.data, 8, 256); !errors.Is(err, ErrStickerAnimationBudget) {
				t.Fatalf("large frames should fall back to a static preview on Old 3DS: %v", err)
			}
			frames, err := DecodeStickerAnimation(context.Background(), sample.data)
			if err != nil {
				t.Fatalf("compose animation frames: %v", err)
			}
			if len(frames) < 2 {
				t.Fatalf("animation has only %d frames", len(frames))
			}
			first := sha256.Sum256(frames[0].Pixels)
			changed := false
			for _, frame := range frames {
				if len(frame.Pixels) != PreviewBytes {
					t.Fatalf("animation frame has %d bytes, want %d", len(frame.Pixels), PreviewBytes)
				}
				if frame.Delay <= 0 {
					t.Fatal("animation frame has no display duration")
				}
				if sha256.Sum256(frame.Pixels) != first {
					changed = true
				}
			}
			if !changed {
				t.Fatal("animation frames never change")
			}
		})
	}
}
