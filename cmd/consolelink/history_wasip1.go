//go:build wasip1

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"whats3ds/internal/inbox"
)

const historyPageSize = 24

// One automatic request can be in flight. Unsolicited history is imported by
// the protocol's single history worker before the next page is requested.
type historyFeed struct {
	importing   atomic.Bool
	budget      chan struct{}
	finished    chan error
	chat        string
	anchor      inbox.Message
	waiting     bool
	response    bool
	responseErr error
	exhausted   bool
	next        time.Time
	deadline    time.Time
}

func (h *historyFeed) attach(c *whatsmeow.Client) {
	h.finished = make(chan error, 1)
	h.budget = make(chan struct{}, 1)
	c.ConsoleAcquireSyncBudget = h.acquire
	c.ConsoleHistoryStarted = func() {
		h.budget <- struct{}{}
		h.importing.Store(true)
		fmt.Fprintln(os.Stdout, "History sync started")
	}
	c.ConsoleHistoryFinished = func(notification *waE2E.HistorySyncNotification, err error) {
		h.importing.Store(false)
		<-h.budget
		fmt.Fprintf(os.Stdout, "History sync finished: type=%d success=%t\n", notification.GetSyncType(), err == nil)
		if notification.GetSyncType() == waE2E.HistorySyncType_ON_DEMAND {
			select {
			case h.finished <- err:
			default:
			}
		}
	}
}

// Let a waiting pin or media job use the working memory between history
// notifications. Acquiring the slot is cancellable when a view closes.
func (h *historyFeed) acquire(ctx context.Context) (func(), error) {
	select {
	case h.budget <- struct{}{}:
		return func() { <-h.budget }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (h *historyFeed) withBudget(ctx context.Context, timeout time.Duration, work func(context.Context) error) error {
	release, err := h.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return work(ctx)
}

type historyRequest struct {
	chat   string
	anchor inbox.Message
	err    error
}

func requestHistory(ctx context.Context, c *whatsmeow.Client, s inbox.Store, chat string) historyRequest {
	anchor, err := s.OldestMessage(ctx, chat)
	if err != nil {
		return historyRequest{chat: chat, err: err}
	}
	jid, err := types.ParseJID(chat)
	if err != nil {
		return historyRequest{chat: chat, err: err}
	}
	msg := c.BuildHistorySyncRequest(&types.MessageInfo{
		MessageSource: types.MessageSource{Chat: jid, IsFromMe: anchor.Outgoing},
		ID:            anchor.ID,
		Timestamp:     time.Unix(anchor.Stamp, 0),
	}, historyPageSize)
	_, err = c.SendPeerMessage(ctx, msg)
	return historyRequest{chat, anchor, err}
}

func (h *historyFeed) step(ctx context.Context, s inbox.Store, now time.Time, chat string, online, manual bool, requests chan<- string, sent <-chan historyRequest) string {
	if h.chat != chat {
		h.chat, h.exhausted, h.next = chat, false, now.Add(4*time.Second)
	}
	if manual {
		h.exhausted, h.next = false, now
	}
	select {
	case result := <-sent:
		if result.err != nil || result.chat != h.chat {
			h.waiting, h.exhausted = false, result.chat == h.chat
			if manual && errors.Is(result.err, sql.ErrNoRows) {
				return "Waiting for the first message"
			}
		} else {
			h.anchor = result.anchor
		}
	default:
	}
	select {
	case err := <-h.finished:
		if h.waiting {
			h.response, h.responseErr = true, err
		}
	default:
	}
	if h.waiting && h.response && h.anchor.ID != "" {
		oldest, dbErr := s.OldestMessage(ctx, h.chat)
		advanced := dbErr == nil && (oldest.Stamp < h.anchor.Stamp ||
			oldest.Stamp == h.anchor.Stamp && oldest.ID < h.anchor.ID)
		h.waiting, h.exhausted = false, h.responseErr != nil || !advanced
		h.next = now.Add(2 * time.Second)
	}

	if h.waiting && now.After(h.deadline) {
		h.waiting, h.exhausted = false, true
	}
	if online && chat != "" && !h.waiting && !h.exhausted && !h.importing.Load() && !now.Before(h.next) {
		requests <- chat
		h.waiting, h.response, h.anchor, h.deadline = true, false, inbox.Message{}, now.Add(40*time.Second)
	}
	if h.waiting {
		return "Loading older messages..."
	}
	return ""
}
