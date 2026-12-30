package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"whats3ds/internal/inbox"
)

func TestHistoryRetriesWithoutReopening(t *testing.T) {
	for _, failedSend := range []bool{true, false} {
		h := historyFeed{chat: "chat"}
		requests := make(chan string, 1)
		sent := make(chan historyRequest, 1)
		now := time.Unix(100, 0)
		step := func() {
			h.step(t.Context(), func(context.Context, string) (inbox.Message, error) { return inbox.Message{ID: "oldest"}, nil }, now, "chat", true, false, requests, sent)
		}
		step()
		<-requests
		now = now.Add(time.Minute)
		step()
		if !h.waiting || len(requests) != 0 {
			t.Fatal("queued work expired before being sent")
		}
		reply := historyRequest{chat: "chat", anchor: inbox.Message{ID: "oldest"}}
		if failedSend {
			reply.err = errors.New("disconnected")
		}
		sent <- reply
		step()
		if !failedSend {
			now = now.Add(41 * time.Second)
			step()
		}
		if h.exhausted || h.waiting || len(requests) > 0 {
			t.Fatal("transient failure must back off without exhausting the chat")
		}
		now = now.Add(time.Minute)
		step()
		if len(requests) != 1 {
			t.Fatal("missing automatic retry")
		}
	}
}

func TestPhotoWaitIsCancellableBeforeDownload(t *testing.T) {
	var viewer photoViewer
	viewer.open(t.Context(), inbox.MediaKey{JID: "chat", ID: "photo"}, inbox.ViewerImage{})
	if _, ok := viewer.ctx.Deadline(); ok {
		t.Fatal("opening a viewer started the download timeout before it had memory")
	}
	h := historyFeed{budget: make(chan struct{}, 1)}
	h.budget <- struct{}{}
	viewer.cancel()
	err := h.withBudget(viewer.ctx, time.Minute, func(context.Context) error {
		t.Fatal("cancelled viewer used memory reserved for sync")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestHistoryYieldsToACompactPreviewBetweenBatches(t *testing.T) {
	h := historyFeed{
		budget:      make(chan struct{}, 1),
		previewTurn: make(chan chan struct{}),
	}
	h.budget <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	previewDone := make(chan error, 1)
	go func() {
		previewDone <- h.withPreviewTurn(ctx, func(work context.Context) error {
			if len(h.budget) != 1 {
				return errors.New("history released the full memory slot for a compact preview")
			}
			deadline, ok := work.Deadline()
			if !ok || time.Until(deadline) > 4*time.Second {
				return errors.New("compact preview needs a short deadline")
			}
			return nil
		}, func(context.Context) error {
			return errors.New("full preview ran while a history batch owned the slot")
		})
	}()
	for {
		h.betweenBatches(ctx)
		select {
		case err := <-previewDone:
			if err != nil {
				t.Fatal(err)
			}
			return
		case <-ctx.Done():
			t.Fatal("history did not grant a turn to the queued preview")
		default:
			time.Sleep(time.Millisecond)
		}
	}
}

func TestHistoryRequestsFirstPageAfterShortIdle(t *testing.T) {
	h := historyFeed{}
	requests := make(chan string, 1)
	sent := make(chan historyRequest)
	now := time.Unix(100, 0)
	h.step(t.Context(), nil, now, "chat", true, false, requests, sent)
	if len(requests) != 0 {
		t.Fatal("changing chats requested history immediately")
	}
	h.step(t.Context(), nil, now.Add(time.Second), "chat", true, false, requests, sent)
	select {
	case got := <-requests:
		if got != "chat" {
			t.Fatalf("requested %q, want chat", got)
		}
	default:
		t.Fatal("history did not start after one second")
	}
}

func TestHistoryBatchStatus(t *testing.T) {
	h := historyFeed{}
	now := time.Now()
	if got := connectionStatus(true, false, true, true, h.batchAge(now), ""); got != "Waiting for history..." {
		t.Fatal(got)
	}
	h.betweenBatches(t.Context())
	now = time.UnixMilli(h.lastBatchMillis.Load()).Add(12 * time.Second)
	if got := connectionStatus(true, false, true, false, h.batchAge(now), "Loading older messages..."); got != "Last batch received 12s ago" {
		t.Fatal(got)
	}
	h.lastBatchMillis.Store(time.Now().Add(-12 * time.Second).UnixMilli())
	h.betweenBatches(t.Context())
	if got := connectionStatus(true, false, true, false, h.batchAge(time.Now()), ""); got != "Last batch received 0s ago" {
		t.Fatal(got)
	}
	if got := connectionStatus(false, false, true, false, 12, "Loading older messages..."); got != "Reconnecting..." {
		t.Fatal(got)
	}
	if got := connectionStatus(true, false, false, false, 12, ""); got != "Connected" {
		t.Fatal(got)
	}
}

func TestHistoryCorrelatesPagesAndCachesOnlyConfirmedStops(t *testing.T) {
	h := historyFeed{finished: make(chan historyResponse, 1)}
	now := time.Now()
	req := make(chan string, 1)
	sent := make(chan historyRequest, 1)
	anchor := inbox.Message{ID: "b", Stamp: 100}
	step := func(chat string, manual bool) {
		h.step(t.Context(), func(context.Context, string) (inbox.Message, error) { return anchor, nil }, now, chat, true, manual, req, sent)
	}
	step("a", true)
	if len(req) != 1 {
		t.Fatal("manual page")
	}
	sent <- historyRequest{id: "first", chat: <-req, anchor: anchor}
	h.finished <- historyResponse{id: "late"}
	step("a", false)
	if !h.waiting || h.exhausted {
		t.Fatal("late reply ended page")
	}
	anchor.ID = "a"
	h.finished <- historyResponse{}
	step("a", false)
	if h.waiting || h.exhausted || h.advances != 1 {
		t.Fatal("missed progress at equal timestamp")
	}
	now = now.Add(time.Second)
	step("a", false)
	if len(req) != 1 {
		t.Fatal("page after progress")
	}
	sent <- historyRequest{id: "second", chat: <-req, anchor: anchor}
	h.finished <- historyResponse{id: "second"}
	step("a", false)
	if !h.exhausted {
		t.Fatal("matching response without progress")
	}
	for range 5 {
		step("b", false)
		step("a", false)
		now = now.Add(2 * time.Second)
		step("a", false)
		if !h.exhausted || len(req) != 0 {
			t.Fatal("forgot unchanged anchor")
		}
	}
	anchor.Stamp--
	step("b", false)
	step("a", false)
	if h.exhausted {
		t.Fatal("new local anchor ignored")
	}
	step("a", true)
	if len(req) != 1 {
		t.Fatal("manual retry")
	}
	sent <- historyRequest{id: "third", chat: <-req, anchor: anchor}
	h.finished <- historyResponse{id: "third"}
	step("b", false)
	if h.exhausted || h.waiting {
		t.Fatal("response crossed chats")
	}
}
