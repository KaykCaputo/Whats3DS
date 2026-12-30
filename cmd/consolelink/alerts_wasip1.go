//go:build wasip1

package main

import (
	"context"
	"fmt"
	"hash/maphash"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"go.mau.fi/whatsmeow/types/events"

	"whats3ds/internal/inbox"
)

//go:wasmimport ctr lidclosed
func lidClosed() uint32

//go:wasmimport ctr notify
func notify(name *byte, n, chat, unread uint32, preview *byte, length uint32) uint32

//go:wasmimport ctr notifyflags
func notifyFlags() uint32

var consoleClosed atomic.Bool

func socketPoll() time.Duration {
	if consoleClosed.Load() {
		return 60 * time.Millisecond
	}
	return 10 * time.Millisecond
}

type pendingAlert struct {
	jid, preview string
	start, due   time.Time
	retries      int
}

type alertQueue struct {
	mu    sync.Mutex
	seed  maphash.Seed
	items [8]pendingAlert
}

func previewText(e *events.Message) string {
	if e.IsEphemeral || e.IsViewOnce || e.IsViewOnceV2 || e.IsViewOnceV2Extension ||
		e.Message.GetExtendedTextMessage().GetContextInfo().GetExpiration() != 0 {
		return ""
	}
	body := e.Message.GetConversation()
	if body == "" {
		body = e.Message.GetExtendedTextMessage().GetText()
	}
	return strings.Clone(inbox.Limit(body, 96))
}

func (q *alertQueue) add(jid, preview string, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	free := -1
	for i := range q.items {
		p := &q.items[i]
		if p.jid == jid {
			p.preview = preview
			return
		}
		if p.jid == "" && free < 0 {
			free = i
		}
	}
	if free >= 0 {
		q.items[free] = pendingAlert{jid: jid, preview: preview, start: now, due: now.Add(1200 * time.Millisecond)}
	}
}

func (q *alertQueue) pop(now time.Time) pendingAlert {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, p := range q.items {
		if p.jid != "" && !now.Before(p.due) {
			q.items[i] = pendingAlert{}
			return p
		}
	}
	return pendingAlert{}
}

func (q *alertQueue) flush(ctx context.Context, s inbox.Store, now time.Time) {
	p := q.pop(now)
	if p.jid == "" || notifyFlags() == 0 || now.Sub(p.start) > 30*time.Second {
		return
	}
	name, count, err := s.Alert(ctx, p.jid, now.Unix())
	if err == nil && (name == "" || count <= 0) {
		return
	}
	if err == nil {
		code := notify(unsafe.StringData(name), uint32(len(name)), uint32(maphash.String(q.seed, p.jid)), uint32(count), unsafe.StringData(p.preview), uint32(len(p.preview)))
		if code == 0 {
			return
		}
		fmt.Printf("Notification: result=%d after_ms=%d\n", code, time.Since(p.start).Milliseconds())
		if code == 1 {
			return
		}
	}
	if p.retries >= 2 {
		return
	}
	p.retries++
	p.due = now.Add(time.Second << p.retries)
	q.mu.Lock()
	defer q.mu.Unlock()
	free := -1
	for i, item := range q.items {
		if item.jid == p.jid {
			return
		}
		if item.jid == "" {
			free = i
		}
	}
	if free >= 0 {
		q.items[free] = p
	}
}
