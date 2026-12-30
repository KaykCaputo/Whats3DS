package main

import (
	"fmt"
	"go.mau.fi/whatsmeow/types/events"
	"sync"
	"time"
)

type deliverySample struct {
	queued, dispatched, handled, saved time.Time
	wait                               time.Duration
	depth                              int
}

type deliveryStats struct {
	mu                         sync.Mutex
	samples                    [16]deliverySample
	received, refreshedThrough uint64
	nextLog                    time.Time
}

func (d *deliveryStats) committed(e *events.Message, start time.Time, wait time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.samples[d.received%uint64(len(d.samples))] = deliverySample{e.ConsoleQueued, e.ConsoleStarted, start, time.Now(), wait, e.ConsoleDepth}
	d.received++
}

func (d *deliveryStats) pending() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.received != d.refreshedThrough
}

func (d *deliveryStats) sequence() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.received
}

func (d *deliveryStats) refreshed(seq uint64, read time.Time, submitted, syncing bool) {
	d.mu.Lock()
	if seq <= d.refreshedThrough {
		d.mu.Unlock()
		return
	}
	from := d.refreshedThrough
	d.refreshedThrough = seq
	now := time.Now()
	size := uint64(len(d.samples))
	if now.Before(d.nextLog) || d.received-from > size {
		d.mu.Unlock()
		return
	}
	sample := d.samples[from%size]
	d.nextLog = now.Add(2 * time.Second)
	d.mu.Unlock()
	queue, dispatch := int64(-1), int64(-1)
	if !sample.queued.IsZero() {
		queue = sample.dispatched.Sub(sample.queued).Milliseconds()
		dispatch = sample.handled.Sub(sample.dispatched).Milliseconds()
	}
	fmt.Printf("Delivery: seq=%d n=%d depth=%d queue_ms=%d dispatch_ms=%d db_wait_ms=%d save_ms=%d refresh_ms=%d view_ms=%d submitted=%t sync=%t\n", from+1, seq-from, sample.depth, queue, dispatch, sample.wait.Milliseconds(), sample.saved.Sub(sample.handled).Milliseconds(), read.Sub(sample.saved).Milliseconds(), now.Sub(read).Milliseconds(), submitted, syncing)
}
