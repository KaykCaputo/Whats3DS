package inbox

import (
	"encoding/base64"
	"testing"
	"time"
)

func TestStickerAnimationFramesAndTiming(t *testing.T) {
	const webp = "UklGRoQAAABXRUJQVlA4WAoAAAACAAAABwAABwAAQU5JTQYAAAAAAAAAAABBTk1GKAAAAAAAAAAAAAcAAAcAAFAAAAJWUDhMDwAAAC8HwAEABxD9j/4HIqL/AQBBTk1GKAAAAAAAAAAAAAcAAAcAAHgAAABWUDhMDwAAAC8HwAEABxDR//4HIqL/AQA="
	data, err := base64.StdEncoding.DecodeString(webp)
	if err != nil {
		t.Fatal(err)
	}
	frames, err := DecodeStickerAnimation(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 || frames[0].Delay != 80*time.Millisecond || frames[1].Delay != 120*time.Millisecond {
		t.Fatalf("unexpected frame count or timing: %d", len(frames))
	}
	if frames[0].Pixels[0] != 255 || frames[1].Pixels[2] != 255 {
		t.Fatal("expected a red frame followed by a blue frame")
	}
	preview, err := StickerPreview(data)
	if err != nil || preview[0] != 255 {
		t.Fatalf("expected a static red preview: %v", err)
	}
}
