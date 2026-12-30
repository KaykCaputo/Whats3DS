//go:build wasip1

package main

import (
	"testing"
	"time"
)

func TestRetryBounds(t *testing.T) {
	for _, closed := range []bool{true, false} {
		limit := 60 * time.Second
		if closed {
			limit = 3 * time.Minute
		}
		window := 2 * time.Second
		for i := 0; i < 1000; i++ {
			delay := retryDelay(i, closed)
			if delay < window/2 || delay >= window {
				t.Fatalf("attempt %d delay %s", i, delay)
			}
			window = min(window*2, limit)
		}
	}
}
