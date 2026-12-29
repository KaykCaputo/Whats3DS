//go:build wasip1

package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"whats3ds/internal/inbox"
)

func TestChatWindowScrollsWithoutQueries(t *testing.T) {
	const total = 60
	loads := 0
	load := func(_ context.Context, offset, limit, filter int, search string) ([]inbox.Chat, error) {
		loads++
		var rows []inbox.Chat
		for i := offset; i < min(total, offset+limit); i++ {
			rows = append(rows, inbox.Chat{JID: fmt.Sprint(i)})
		}
		return rows, nil
	}
	var window chatWindow
	check := func(offset int, version uint64, syncing bool) {
		t.Helper()
		rows, more, err := window.page(t.Context(), load, version, offset, 0, "", syncing)
		want := max(0, min(inbox.ViewRows, total-offset))
		if err != nil || len(rows) != want || more != (offset+inbox.ViewRows < total) {
			t.Fatalf("offset %d: %d rows, more=%v, err=%v", offset, len(rows), more, err)
		}
		for i, row := range rows {
			if row.JID != fmt.Sprint(offset+i) {
				t.Fatalf("offset %d shows %s in row %d", offset, row.JID, i)
			}
		}
	}
	for offset := 0; offset <= total-inbox.ViewRows; offset++ {
		check(offset, 1, false)
	}
	for offset := total - inbox.ViewRows; offset >= 0; offset-- {
		check(offset, 1, false)
	}
	if loads > 10 {
		t.Errorf("a full scroll down and up ran %d queries", loads)
	}
	before := loads
	check(0, 2, true)
	check(total+3, 2, true)
	if loads != before+2 {
		t.Errorf("a changed list reloaded %d times, want 2", loads-before)
	}
}

func TestSendingMessageShowsAtOnce(t *testing.T) {
	page := make([]inbox.Message, inbox.ViewMessages)
	for i := range page {
		page[i] = inbox.Message{ID: fmt.Sprint(i), Body: "old", Stamp: 50}
	}
	got := withSending(page, "chat", "mañana", 100)
	if len(got) != inbox.ViewMessages || got[0].Body != "mañana" || got[0].Receipt != inbox.ReceiptSending || got[1].ID != "0" || page[0].ID != "0" {
		t.Fatalf("got %+v", got)
	}
	stored := append([]inbox.Message{{ID: "real", Body: "mañana", Outgoing: true, Stamp: 101}}, page[:5]...)
	if got := withSending(stored, "chat", "mañana", 100); got[0].ID != "real" || got[1].ID != "0" {
		t.Fatal("the stored copy was duplicated")
	}
}

func TestMessageTimesFollowTheConsoleClock(t *testing.T) {
	defer setLocalZone(0)
	console := time.Date(2026, 12, 26, 14, 13, 40, 0, time.UTC)
	server := time.Date(2026, 12, 26, 13, 13, 10, 0, time.UTC)
	zone, ok := clockZone(server.Sub(console))
	if !ok || zone != 3600 {
		t.Fatalf("zone = %d, %v", zone, ok)
	}
	if !setLocalZone(zone) || setLocalZone(zone) {
		t.Fatal("zone change was not reported once")
	}
	if got := chatTime(server.Unix()); got != "14:13" {
		t.Fatalf("message time = %s, want 14:13", got)
	}
	if got := listTime(server.Unix(), console); got != "14:13" {
		t.Fatalf("today = %s", got)
	}
	if got := listTime(time.Date(2026, 12, 25, 23, 30, 0, 0, time.UTC).Unix(), console); got != "00:30" {
		t.Fatalf("after midnight = %s", got)
	}
	if got := listTime(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC).Unix(), console); got != "25/12" {
		t.Fatalf("yesterday = %s", got)
	}
	if got := serverNow(console); got != console.Unix()-3600 {
		t.Fatalf("server time = %d", got)
	}
	if zone, ok := clockZone(-(5*time.Hour + 30*time.Minute + 20*time.Second)); !ok || zone != 5*3600+1800 {
		t.Fatalf("India = %d, %v", zone, ok)
	}
	if _, ok := clockZone(40 * 24 * time.Hour); ok {
		t.Fatal("a wrong console date produced a time zone")
	}
}
