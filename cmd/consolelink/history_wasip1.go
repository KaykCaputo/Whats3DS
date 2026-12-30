//go:build wasip1

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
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
	resume          chan struct{}
	importing       atomic.Bool
	lastBatchMillis atomic.Int64
	budget          chan struct{}
	previewTurn     chan chan struct{}
	nextPreview     time.Time
	nextCollect     time.Time
	lowMemory       bool
	batchCount      int
	startedAt       time.Time
	finished        chan error
	chat            string
	anchor          inbox.Message
	waiting         bool
	response        bool
	responseErr     error
	exhausted       bool
	retryDelay      time.Duration
	requestedChat   string
	next            time.Time
	deadline        time.Time
}

func (h *historyFeed) attach(c *whatsmeow.Client) {
	_, reserved := guestMemoryReservation()
	h.lowMemory = reserved < 432
	h.resume = make(chan struct{})
	c.ConsoleResume = h.resume
	h.finished = make(chan error, 1)
	h.budget = make(chan struct{}, 1)
	h.previewTurn = make(chan chan struct{})
	c.ConsoleAcquireSyncBudget = h.acquire
	if h.lowMemory {
		c.ConsoleAppStateCheckpoint = h.collectIfNeeded
	}
	c.ConsoleHistoryStarted = func() {
		h.budget <- struct{}{}
		h.batchCount = 0
		h.startedAt = time.Now()
		h.lastBatchMillis.Store(0)
		h.importing.Store(true)
		fmt.Fprintln(os.Stdout, "History sync started")
	}
	c.ConsoleHistoryFile = openHistoryFile
	c.ConsoleHistoryBatch = h.betweenBatches
	c.ConsoleHistoryFinished = func(notification *waE2E.HistorySyncNotification, err error) {
		h.importing.Store(false)
		<-h.budget
		fmt.Fprintf(os.Stdout, "History sync finished: type=%d success=%t batches=%d ms=%d\n",
			notification.GetSyncType(), err == nil, h.batchCount, time.Since(h.startedAt).Milliseconds())
		if notification.GetSyncType() == waE2E.HistorySyncType_ON_DEMAND {
			select {
			case h.finished <- err:
			default:
			}
		}
	}
}

func (h *historyFeed) batchAge(now time.Time) int64 {
	last := h.lastBatchMillis.Load()
	if last == 0 {
		return -1
	}
	return max(0, now.UnixMilli()-last) / 1000
}

func connectionStatus(online, stale, importing, empty bool, age int64, history string) string {
	switch {
	case !online:
		return "Reconnecting..."
	case stale:
		return "Waiting for network..."
	case importing && age >= 0:
		return fmt.Sprintf("Last batch received %ds ago", age)
	case importing:
		return "Waiting for history..."
	case history != "":
		return history
	case empty:
		return "Waiting for history..."
	default:
		return "Connected"
	}
}

// Let one compact preview run after a committed batch. Keep the main
// memory slot occupied so full photos and app-state downloads cannot overlap.
func (h *historyFeed) betweenBatches(ctx context.Context) {
	h.batchCount++
	now := time.Now()
	h.lastBatchMillis.Store(now.UnixMilli())
	if ctx.Err() != nil {
		return
	}
	h.collectIfNeeded()
	if now.Before(h.nextPreview) {
		return
	}
	select {
	case done := <-h.previewTurn:
		<-done
		h.nextPreview = time.Now().Add(500 * time.Millisecond)
	default:
	}
}

func (h *historyFeed) collectIfNeeded() {
	if h.lowMemory && !time.Now().Before(h.nextCollect) && !mediaMemoryAvailable(1<<20) {
		runtime.GC()
		h.nextCollect = time.Now().Add(2 * time.Second)
	}
}

func (h *historyFeed) withPreviewTurn(ctx context.Context, compact, regular func(context.Context) error) error {
	return h.withTurn(ctx, 4*time.Second, compact, regular)
}

func (h *historyFeed) withTurn(ctx context.Context, limit time.Duration, compact, regular func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if compact == nil {
		return h.withBudget(ctx, 18*time.Second, regular)
	}
	done := make(chan struct{})
	select {
	case h.budget <- struct{}{}:
		defer func() { <-h.budget }()
		work, cancel := context.WithTimeout(ctx, 18*time.Second)
		defer cancel()
		return regular(work)
	case h.previewTurn <- done:
		ok := false
		if mediaMemoryAvailable(512 << 10) {
			work, cancel := context.WithTimeout(ctx, limit)
			ok = compact(work) == nil
			cancel()
		}
		close(done)
		if ok {
			return nil
		}
		return h.withBudget(ctx, 18*time.Second, regular)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func mediaMemoryAvailable(headroom int64) bool {
	samples := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(samples)
	used := int64(samples[0].Value.Uint64() - samples[1].Value.Uint64())
	return used+headroom < debug.SetMemoryLimit(-1)
}

// Let a waiting pin or media job use the working memory between history
// notifications. Acquiring the slot is cancellable when a view closes.
func (h *historyFeed) acquire(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case h.budget <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-h.budget
			return nil, err
		}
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

var errHistoryWindow = errors.New("reached the 30-day history limit")

func requestHistory(ctx context.Context, c *whatsmeow.Client, s inbox.Store, chat string) historyRequest {
	anchor, err := s.OldestMessage(ctx, chat)
	if err != nil {
		return historyRequest{chat: chat, err: err}
	}
	if anchor.Stamp <= inbox.HistoryCutoff(time.Now()) {
		return historyRequest{chat: chat, err: errHistoryWindow}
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

func (h *historyFeed) retry(now time.Time) {
	h.waiting = false
	h.retryDelay = min(time.Minute, max(4*time.Second, 2*h.retryDelay))
	h.next = now.Add(h.retryDelay)
}

func (h *historyFeed) step(ctx context.Context, s inbox.Store, now time.Time, chat string, online, manual bool, requests chan<- string, sent <-chan historyRequest) string {
	if h.chat != chat {
		h.chat, h.exhausted, h.next, h.retryDelay = chat, false, now.Add(time.Second), 0
	}
	if manual {
		h.exhausted, h.next, h.retryDelay = false, now, 0
	}
	select {
	case result := <-sent:
		if result.err != nil && result.chat != h.chat {
			h.waiting = false
		} else if errors.Is(result.err, errHistoryWindow) {
			h.waiting, h.exhausted = false, true
		} else if result.err != nil {
			h.retry(now)
			if manual && errors.Is(result.err, sql.ErrNoRows) {
				return "Waiting for the first message"
			}
		} else {
			h.anchor = result.anchor
			h.deadline = now.Add(40 * time.Second)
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
		if h.requestedChat != h.chat {
			h.waiting = false
		} else {
			oldest, dbErr := s.OldestMessage(ctx, h.chat)
			advanced := dbErr == nil && (oldest.Stamp < h.anchor.Stamp ||
				oldest.Stamp == h.anchor.Stamp && oldest.ID < h.anchor.ID)
			if h.responseErr != nil || dbErr != nil {
				h.retry(now)
			} else {
				h.waiting, h.exhausted, h.retryDelay = false, !advanced, 0
				h.next = now.Add(350 * time.Millisecond)
			}
		}
	}

	if h.waiting && !h.deadline.IsZero() && now.After(h.deadline) {
		h.retry(now)
	}
	if online && chat != "" && !h.waiting && !h.exhausted && !h.importing.Load() && !now.Before(h.next) {
		requests <- chat
		h.waiting, h.response, h.anchor, h.deadline = true, false, inbox.Message{}, time.Time{}
		h.requestedChat = chat
	}
	if h.waiting {
		return "Loading older messages..."
	}
	return ""
}
