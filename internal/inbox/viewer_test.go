package inbox

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func TestDecodeViewerFitsScreenAndHonorsPixelBudget(t *testing.T) {
	source := image.NewNRGBA(image.Rect(0, 0, 800, 400))
	for y := 0; y < source.Bounds().Dy(); y++ {
		for x := 0; x < source.Bounds().Dx(); x++ {
			source.SetNRGBA(x, y, color.NRGBA{R: 220, A: 255})
		}
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, source, &jpeg.Options{Quality: 70}); err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeViewer(context.Background(), encoded.Bytes(), 640*640)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(decoded.Pixels)
	if decoded.Width != ViewerWidth || decoded.Height != 200 {
		t.Fatalf("got %dx%d, want %dx%d", decoded.Width, decoded.Height, ViewerWidth, 200)
	}
	if _, err := DecodeViewer(context.Background(), encoded.Bytes(), 128*128); err == nil {
		t.Fatal("decoded image above requested pixel budget")
	}
}

func TestDecodeViewerRejectsCancelledAndInvalidInput(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := DecodeViewer(ctx, []byte{0xff, 0xd8}, 640*640); err == nil {
		t.Fatal("decoded with a cancelled context")
	}
	if _, err := DecodeViewer(context.Background(), []byte("not an image"), 640*640); err == nil {
		t.Fatal("accepted invalid image")
	}
}
