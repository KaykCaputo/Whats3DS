//go:build wasip1

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"
	"unsafe"
)

// The native adapter returns negative libcurl result codes.
type connectError int32

const (
	tlsDNS         connectError = 6
	tlsTCP         connectError = 7
	tlsMemory      connectError = 27
	tlsTimeout     connectError = 28
	tlsHandshake   connectError = 35
	tlsEmpty       connectError = 52
	tlsSend        connectError = 55
	tlsReceive     connectError = 56
	tlsCertificate connectError = 60
	tlsWaiting     connectError = 89
)

func (e connectError) Error() string {
	var message string
	switch e {
	case tlsDNS, tlsTCP:
		message = "Could not reach WhatsApp. Check the Wi-Fi connection."
	case tlsMemory:
		message = "Not enough memory for a secure connection."
	case tlsTimeout:
		message = "The secure connection timed out."
	case tlsCertificate:
		message = "Could not verify the server certificate."
	default:
		message = "Could not open a secure connection."
	}
	return fmt.Sprintf("%s (TLS %d)", message, e)
}

func dialConsoleTLS(ctx context.Context, _ string, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" || !(allowedHost(host) || updateHost(host)) {
		return nil, errors.New("unexpected TLS host")
	}
	work, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	conn, err := retryConsoleTLS(work, func(ctx context.Context) (net.Conn, error) {
		return openConsoleTLS(ctx, host, address)
	})
	if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return nil, tlsTimeout
	}
	return conn, err
}

func retryConsoleTLS(ctx context.Context, open func(context.Context) (net.Conn, error)) (net.Conn, error) {
	conn, err := open(ctx)
	if !retryableTLS(err) {
		return conn, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(250 * time.Millisecond):
		return open(ctx)
	}
}

func retryableTLS(err error) bool {
	var failure connectError
	if !errors.As(err, &failure) {
		return false
	}
	switch failure {
	case tlsDNS, tlsTCP, tlsMemory, tlsTimeout, tlsHandshake, tlsEmpty, tlsSend, tlsReceive:
		return true
	default:
		return false
	}
}

func openConsoleTLS(ctx context.Context, host, address string) (net.Conn, error) {
	var fd int32
	for ctx.Err() == nil {
		fd = dial(unsafe.StringData(host), uint32(len(host)))
		if fd != -int32(tlsWaiting) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if fd <= 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, connectError(-fd)
	}
	for ctx.Err() == nil {
		state := dialpoll(fd)
		if state == 1 {
			return &socket{fd: fd, host: address}, nil
		}
		if state < 0 {
			hangup(fd)
			return nil, connectError(-state)
		}
		time.Sleep(10 * time.Millisecond)
	}
	hangup(fd)
	return nil, ctx.Err()
}
