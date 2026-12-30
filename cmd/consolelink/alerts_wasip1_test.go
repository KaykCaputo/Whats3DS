//go:build wasip1

package main

import (
	"errors"
	"slices"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"

	"whats3ds/internal/whatsapp"
)

func TestGroupNameRetries(t *testing.T) {
	now := time.Unix(1000, 0)
	g := groupNames{retry: make(map[string]time.Time)}
	groups := []string{"a", "b", "c"}
	if got := g.next(groups, now); !slices.Equal(got, groups) {
		t.Fatalf("first round = %q", got)
	}
	if g.failed("a", errors.Join(whatsapp.ErrNoGroupName, whatsmeow.ErrIQForbidden), now) {
		t.Error("a group without a name stopped the others")
	}
	if g.failed("b", errors.New("timeout"), now) {
		t.Error("a timeout stopped the others")
	}
	if got := g.next(groups, now.Add(time.Second)); !slices.Equal(got, []string{"c"}) {
		t.Errorf("right after = %q", got)
	}
	if got := g.next(groups, now.Add(2*time.Minute)); !slices.Equal(got, []string{"b", "c"}) {
		t.Errorf("minutes later = %q", got)
	}
	if !g.failed("c", whatsmeow.ErrIQRateOverLimit, now) || g.next(groups, now.Add(time.Minute)) != nil {
		t.Error("kept asking over the rate limit")
	}
	if got := g.next(groups, now.Add(25*time.Hour)); !slices.Equal(got, groups) {
		t.Errorf("a day later = %q", got)
	}
}

func TestSocketRestsWhileClosed(t *testing.T) {
	defer consoleClosed.Store(false)
	open := socketPoll()
	consoleClosed.Store(true)
	if closed := socketPoll(); closed <= open || closed > 100*time.Millisecond {
		t.Errorf("poll every %v open and %v closed", open, closed)
	}
}

func TestNotificationsGroupWithoutExtendingDeadline(t *testing.T) {
	var q alertQueue
	now := time.Unix(0, 0)
	q.add("chat", "one", now)
	q.add("chat", "two", now.Add(time.Second))
	q.add("other", "", now.Add(time.Second))
	if q.pop(now.Add(time.Second)).jid != "" {
		t.Fatal("published too early")
	}
	if got := q.pop(now.Add(2 * time.Second)); got.jid != "chat" || got.preview != "two" {
		t.Fatalf("wrong group %+v", got)
	}
	if got := q.pop(now.Add(3 * time.Second)); got.jid != "other" {
		t.Fatalf("wrong group %+v", got)
	}
	if q.pop(now.Add(4*time.Second)).jid != "" {
		t.Fatal("duplicate")
	}
}

func TestNotificationPrivacy(t *testing.T) {
	e := &events.Message{Message: &waE2E.Message{Conversation: new("preview")}}
	if previewText(e) != "preview" {
		t.Fatal("missing text")
	}
	e.IsEphemeral = true
	if previewText(e) != "" {
		t.Fatal("ephemeral preview")
	}
	e.IsEphemeral = false
	e.IsViewOnce = true
	if previewText(e) != "" {
		t.Fatal("single-view preview")
	}
}
