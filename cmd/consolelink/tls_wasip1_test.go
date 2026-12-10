//go:build wasip1

package main

import (
	"context"
	"errors"
	"net"
	"testing"
)

func TestConsoleTLSRetriesTransientFailures(t *testing.T) {
	for _, test := range []struct {
		name   string
		first  connectError
		second error
		calls  int
		want   error
	}{
		{name: "retries handshake", first: tlsHandshake, calls: 2},
		{name: "retries after pressure", first: tlsMemory, calls: 2},
		{name: "returns the remaining error", first: tlsTCP, second: tlsTimeout, calls: 2, want: tlsTimeout},
		{name: "rejects an invalid certificate", first: tlsCertificate, calls: 1, want: tlsCertificate},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			_, err := retryConsoleTLS(t.Context(), func(context.Context) (net.Conn, error) {
				calls++
				if calls == 1 {
					return nil, test.first
				}
				return nil, test.second
			})
			if !errors.Is(err, test.want) || calls != test.calls {
				t.Fatalf("retryConsoleTLS() error = %v, calls = %d, want %v and %d", err, calls, test.want, test.calls)
			}
		})
	}
}

func TestConsoleTLSCancellationStopsRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	_, err := retryConsoleTLS(ctx, func(context.Context) (net.Conn, error) {
		calls++
		cancel()
		return nil, tlsHandshake
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("retryConsoleTLS() error = %v, calls = %d, want context.Canceled and 1", err, calls)
	}
}
