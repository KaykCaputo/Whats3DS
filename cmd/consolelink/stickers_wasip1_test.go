//go:build wasip1

package main

import (
	"bytes"
	"testing"
	"time"

	"whats3ds/internal/inbox"
)

func TestGalleryStickerStartsAndAdvancesPlayback(t *testing.T) {
	ctx := t.Context()
	a := attachments{mode: attachStickers, localCount: 1, stickerCtx: ctx,
		stickerNext: 1, stickerLoading: true, stickerResults: make(chan stickerResult, 1)}
	first := bytes.Repeat([]byte{1}, inbox.PreviewBytes)
	second := bytes.Repeat([]byte{2}, inbox.PreviewBytes)
	a.stickerResults <- stickerResult{ctx: ctx, preview: first, animationRead: true,
		frames: []inbox.StickerFrame{{Pixels: first, Delay: time.Second}, {Pixels: second, Delay: time.Second}}}
	if _, changed := a.tick(); !changed || a.stickerMotion == nil {
		t.Fatal("gallery did not start playback")
	}
	motion := a.stickerMotion
	if motion.advance(motion.next.Add(-time.Millisecond)) || !motion.advance(motion.next) ||
		!bytes.Equal(motion.frames[motion.index].Pixels, second) {
		t.Fatal("gallery did not advance to the second frame at its deadline")
	}
	a.stopStickerRequest()
	if a.stickerMotion != nil {
		t.Fatal("gallery retained playback after closing the sticker page")
	}
}
