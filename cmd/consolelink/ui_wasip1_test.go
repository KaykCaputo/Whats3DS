//go:build wasip1

package main

import (
	"bytes"
	"context"
	"testing"

	"whats3ds/internal/inbox"
)

func TestMessagePageInvalidation(t *testing.T) {
	var page messagePage
	calls := 0
	load := func(ctx context.Context, chat string, offset int) ([]inbox.Message, error) {
		calls++
		if calls == 4 {
			return nil, inbox.ErrStorageMemory
		}
		return []inbox.Message{{JID: chat, Stamp: int64(calls)}}, nil
	}
	check := func(chat string, offset int, revision uint64, want int64) {
		t.Helper()
		rows, err := page.read(t.Context(), load, chat, offset, revision)
		if err != nil || len(rows) != 1 || rows[0].JID != chat || rows[0].Stamp != want {
			t.Fatalf("chat %s, offset %d, revision %d: rows=%v, err=%v", chat, offset, revision, rows, err)
		}
	}
	for range 1000 {
		check("a", 0, 1, 1)
	}
	check("b", 0, 1, 2)
	check("b", 1, 1, 3)
	if _, err := page.read(t.Context(), load, "b", 1, 2); err != inbox.ErrStorageMemory {
		t.Fatalf("revision change returned %v", err)
	}
	check("b", 1, 2, 5)
}

func TestReuseVisiblePreview(t *testing.T) {
	from, to := make([]byte, inbox.ViewPhotoSize), make([]byte, inbox.ViewPhotoSize)
	key := inbox.MediaKey{JID: "a", ID: "same"}
	slots := previewSlots{1: key}
	if slots.reuse(key, nil, to, 0) || slots.reuse(inbox.MediaKey{JID: "b", ID: "same"}, from, to, 0) {
		t.Fatal("reused a missing preview or one from another chat")
	}
	for _, size := range []int{inbox.AvatarStride - 1, inbox.PreviewBytes} {
		inbox.PutViewMedia(from, 1, bytes.Repeat([]byte{7}, size))
		if !slots.reuse(key, from, to, 0) {
			t.Fatal("missed a visible preview after scrolling")
		}
		start := inbox.ViewAvatarSize
		next := start + inbox.MediaStride
		if !bytes.Equal(from[next:next+inbox.MediaStride], to[start:next]) || to[next] != 0 {
			t.Fatal("incorrect preview format, pixels or slot boundary")
		}
	}
}

func TestReplyTargetsBottomMessageOfDisplayedRevision(t *testing.T) {
	ids := [inbox.ViewMessages]string{"older", "selected"}
	got := replyTarget(replyAction|54, 54, ids)
	ids[2] = "new arrival"
	if got != "selected" || replyTarget(replyAction|54, 55, ids) != "" {
		t.Fatal("reply followed a newer message")
	}
	ids[2] = sendingID
	if replyTarget(replyAction|55, 55, ids) != "" || replyTarget(replyAction|55, 55, [inbox.ViewMessages]string{}) != "" {
		t.Fatal("reply without a saved message")
	}
}
