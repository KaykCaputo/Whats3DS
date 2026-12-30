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
	alerts          alertQueue
	delivery        deliveryStats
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
	finished        chan historyResponse
	requestID       string
	sentAt          time.Time
	stops           [16]historyStop
	stopIndex       int
	pages           int
	advances        int
	retries         int
	unconfirmed     bool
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
	h.finished = make(chan historyResponse, 4)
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
			case h.finished <- historyResponse{notification.GetPeerDataRequestSessionID(), err}:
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
	runtime.Gosched()
	h.collectIfNeeded()
	if consoleClosed.Load() || h.delivery.pending() && h.batchCount%8 != 0 || now.Before(h.nextPreview) {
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

type historyStop struct {
	chat, id string
	stamp    int64
	until    time.Time
}

type historyResponse struct {
	id  string
	err error
}

type historyRequest struct {
	id     string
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
		return historyRequest{chat: chat, anchor: anchor, err: errHistoryWindow}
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
	res, err := c.SendPeerMessage(ctx, msg)
	return historyRequest{res.ID, chat, anchor, err}
}

func (h *historyFeed) finishPage(now time.Time, reason string) {
	h.waiting = false
	fmt.Printf("History page: reason=%s requests=%d advanced=%d retries=%d ms=%d\n", reason, h.pages, h.advances, h.retries, now.Sub(h.sentAt).Milliseconds())
}

func (h *historyFeed) retry(now time.Time, reason string) {
	h.retries++
	h.finishPage(now, reason)
	if h.requestedChat != h.chat {
		return
	}
	h.retryDelay = min(time.Minute, max(4*time.Second, 2*h.retryDelay))
	h.next = now.Add(h.retryDelay)
}

func (h *historyFeed) pause(now time.Time, reason string) {
	h.finishPage(now, reason)
	h.exhausted = true
	h.next = now.Add(2 * time.Minute)
	h.stops[h.stopIndex] = historyStop{h.chat, h.anchor.ID, h.anchor.Stamp, h.next}
	h.stopIndex = (h.stopIndex + 1) % len(h.stops)
}

func (h *historyFeed) step(ctx context.Context, lookup func(context.Context, string) (inbox.Message, error), now time.Time, chat string, online, manual bool, requests chan<- string, sent <-chan historyRequest) string {
	if h.chat != chat || manual {
		h.chat, h.exhausted, h.next, h.retryDelay = chat, false, now.Add(time.Second), 0
		if manual {
			h.next = now
		}
		for i, stop := range h.stops {
			if chat == "" || stop.chat != chat {
				continue
			}
			h.stops[i] = historyStop{}
			if !manual && now.Before(stop.until) {
				oldest, err := lookup(ctx, chat)
				if err == nil && oldest.ID == stop.id && oldest.Stamp == stop.stamp {
					h.stops[i] = stop
					h.exhausted, h.next = true, stop.until
				}
			}
		}
	}
	if !now.Before(h.next) {
		h.exhausted = false
	}
	select {
	case result := <-sent:
		h.anchor, h.requestID = result.anchor, result.id
		if errors.Is(result.err, errHistoryWindow) && result.chat == chat {
			h.pause(now, "retention")
		} else if result.err != nil {
			h.retry(now, "send")
			if manual && errors.Is(result.err, sql.ErrNoRows) {
				return "Waiting for the first message"
			}
		} else {
			h.deadline = now.Add(40 * time.Second)
		}
	default:
	}
	if !h.waiting || !h.deadline.IsZero() {
		select {
		case response := <-h.finished:
			if h.waiting {
				if h.requestID != "" && response.id == h.requestID {
					h.response, h.responseErr = true, response.err
				} else {
					h.unconfirmed = true
				}
			}
		default:
		}
	}
	expired := !h.deadline.IsZero() && !now.Before(h.deadline)
	if h.waiting && h.anchor.ID != "" && (h.response || h.unconfirmed || expired) {
		if h.requestedChat != chat {
			if h.response || expired {
				h.finishPage(now, "switched")
			}
		} else {
			oldest, err := lookup(ctx, chat)
			switch {
			case err != nil:
				h.retry(now, "storage")
			case oldest.Stamp < h.anchor.Stamp || oldest.Stamp == h.anchor.Stamp && oldest.ID < h.anchor.ID:
				h.advances++
				h.finishPage(now, "advanced")
				h.next, h.retryDelay = now.Add(350*time.Millisecond), 0
			case h.response && h.responseErr != nil:
				h.retry(now, "import")
			case h.response:
				h.pause(now, "unchanged")
			case expired:
				h.retry(now, "timeout")
			}
		}
		h.unconfirmed = false
	}
	if online && chat != "" && !h.waiting && !h.exhausted && !h.importing.Load() && !now.Before(h.next) {
		select {
		case requests <- chat:
			h.waiting, h.response, h.anchor, h.deadline = true, false, inbox.Message{}, time.Time{}
			h.requestedChat, h.sentAt = chat, now
			h.pages++
		default:
		}
	}
	if h.waiting && h.requestedChat == chat {
		return "Loading older messages..."
	}
	return ""
}
