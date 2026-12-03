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
		step := func() { h.step(t.Context(), inbox.Store{}, now, "chat", true, false, requests, sent) }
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
	viewer.open(t.Context(), inbox.MediaKey{JID: "chat", ID: "photo"}, nil)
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
