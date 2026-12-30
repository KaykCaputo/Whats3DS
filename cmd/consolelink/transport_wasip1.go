//go:build wasip1

package main

import (
	"fmt"
	"math/rand/v2"
	"sync"
	"time"
)

type transportHealth struct {
	mu                        sync.Mutex
	attempts, probes, replies uint64
	since                     time.Time
}

func retryDelay(attempt int, closed bool) time.Duration {
	limit := 60 * time.Second
	if closed {
		limit = 3 * time.Minute
	}
	window := min(limit, (2*time.Second)<<min(max(attempt, 0), 7))
	return window/2 + time.Duration(rand.Int64N(int64(window/2)))
}

func (h *transportHealth) retry(attempt int) time.Duration {
	delay := retryDelay(attempt, consoleClosed.Load())
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.since.IsZero() {
		h.since = time.Now()
	}
	h.attempts++
	if attempt < 4 || attempt%10 == 0 {
		fmt.Printf("Reconnect: attempts=%d delay_ms=%d\n", h.attempts, delay.Milliseconds())
	}
	return delay
}

func (h *transportHealth) connected() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.since.IsZero() {
		fmt.Printf("Reconnect: authenticated after_ms=%d\n", time.Since(h.since).Milliseconds())
		h.since = time.Time{}
	}
}

func (h *transportHealth) heartbeat(ok bool, elapsed time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.probes++
	if ok {
		h.replies++
	}
	if !ok || h.probes%10 == 1 {
		fmt.Printf("Keepalive: attempts=%d replies=%d elapsed_ms=%d\n", h.probes, h.replies, elapsed.Milliseconds())
	}
}
