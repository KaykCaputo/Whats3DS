//go:build wasip1

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"

	"whats3ds/internal/inbox"
	"whats3ds/internal/whatsapp"
)

//go:wasmimport ctr dial
func dial(host *byte, n uint32) int32

//go:wasmimport ctr dialpoll
func dialpoll(fd int32) int32

//go:wasmimport ctr readtls
func readtls(fd int32, b *byte, n uint32) int32

//go:wasmimport ctr writetls
func writetls(fd int32, b *byte, n uint32) int32

//go:wasmimport ctr hangup
func hangup(fd int32)

//go:wasmimport ctr display
func display(b *byte, side uint32)

//go:wasmimport ctr status
func displayStatus(b *byte, n uint32)

func sessionStatus(message string) {
	displayStatus(unsafe.StringData(message), uint32(len(message)))
}

type address string

func (a address) Network() string { return "tcp" }
func (a address) String() string  { return string(a) }

type socket struct {
	fd              int32
	host            string
	mu              sync.Mutex
	readMu, writeMu sync.Mutex
	closed          bool
	readBy, writeBy time.Time
}

func (s *socket) LocalAddr() net.Addr  { return address("3DS") }
func (s *socket) RemoteAddr() net.Addr { return address(s.host) }
func (s *socket) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		hangup(s.fd)
		s.closed = true
	}
	return nil
}
func (s *socket) SetReadDeadline(t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readBy = t
	return nil
}
func (s *socket) SetWriteDeadline(t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writeBy = t
	return nil
}
func (s *socket) SetDeadline(t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readBy = t
	s.writeBy = t
	return nil
}
func (s *socket) transfer(b []byte, writeLimit time.Time) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	delay := time.Millisecond
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return 0, net.ErrClosed
		}
		deadline := s.readBy
		if !writeLimit.IsZero() {
			deadline = s.writeBy
			if deadline.IsZero() || writeLimit.Before(deadline) {
				deadline = writeLimit
			}
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			s.mu.Unlock()
			return 0, os.ErrDeadlineExceeded
		}
		var n int32
		if !writeLimit.IsZero() {
			n = writetls(s.fd, unsafe.SliceData(b), uint32(len(b)))
		} else {
			n = readtls(s.fd, unsafe.SliceData(b), uint32(len(b)))
		}
		s.mu.Unlock()
		switch {
		case n > 0:
			return int(n), nil
		case n == 0:
			return 0, io.EOF
		case n == -2:
			time.Sleep(delay)
			delay = min(10*time.Millisecond, delay*2)
		default:
			return 0, errors.New("console TLS socket failed")
		}
	}
}
func (s *socket) Read(b []byte) (int, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	return s.transfer(b, time.Time{})
}
func (s *socket) Write(b []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	limit := time.Now().Add(15 * time.Second)
	total := 0
	for total < len(b) {
		n, err := s.transfer(b[total:], limit)
		total += n
		if err != nil {
			s.Close()
			return total, err
		}
	}
	return total, nil
}

//go:wasmimport ctr membudget
func membudget() uint32

func run() error {
	// The guest's soft GC target excludes the static WASM image. Only raise
	// it when the host actually obtained the larger reservation.
	limit, gc := int64(10<<20), 30
	switch pages := membudget(); {
	case pages >= 640:
		limit, gc = 16<<20, 55
	case pages >= 576:
		limit, gc = 15<<20, 45
	}
	debug.SetMemoryLimit(limit)
	debug.SetGCPercent(gc)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sessionStatus("Opening local session database...")
	db, err := sql.Open("ctr-sqlite", "")
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	container := sqlstore.NewWithDB(db, "sqlite3", nil)
	defer container.Close()
	if err := container.Upgrade(ctx); err != nil {
		return fmt.Errorf("device store: %w", err)
	}
	sessionStatus("Loading saved device...")
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		return fmt.Errorf("load saved device: %w", err)
	}
	store.SetOSInfo("Whats3DS", [3]uint32{0, 1, 0})
	// Keep the first download useful on the original console’s memory budget.
	history := store.DeviceProps.HistorySyncConfig
	history.InlineInitialPayloadInE2EeMsg = new(false)
	history.RecentSyncDaysLimit = new(uint32(30))
	history.FullSyncDaysLimit = new(uint32(30))
	history.FullSyncSizeMbLimit = new(uint32(3))
	history.InitialSyncMaxMessagesPerChat = new(uint32(24))
	history.ThumbnailSyncDaysLimit = new(uint32(30))
	history.OnDemandReady = new(true)
	history.SupportInlineContacts = new(true)
	transport := &http.Transport{DisableKeepAlives: true, TLSHandshakeTimeout: 20 * time.Second, ResponseHeaderTimeout: 30 * time.Second, DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("plain HTTP disabled") }, DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil || port != "443" || !(allowedHost(host) || updateHost(host)) {
			return nil, errors.New("unexpected WhatsApp host")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fd := dial(unsafe.StringData(host), uint32(len(host)))
		if fd < 0 {
			return nil, errors.New("TLS connection failed")
		}
		deadline := time.Now().Add(20 * time.Second)
		for {
			if err := ctx.Err(); err != nil {
				hangup(fd)
				return nil, err
			}
			if time.Now().After(deadline) {
				hangup(fd)
				return nil, os.ErrDeadlineExceeded
			}
			state := dialpoll(fd)
			if state < 0 {
				hangup(fd)
				if state == -60 { // CURLE_PEER_FAILED_VERIFICATION
					return nil, errors.New("WhatsApp certificate could not be verified; check the console date and time")
				}
				return nil, errors.New("TLS connection failed")
			}
			if state == 1 {
				return &socket{fd: fd, host: addr}, nil
			}
			time.Sleep(10 * time.Millisecond)
		}
	}}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{Transport: whatsapp.MediaBudgetTransport{Base: transport}, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) == 0 || len(via) >= 5 || req.URL.Scheme != "https" || !(allowedHost(req.URL.Hostname()) || (updateHost(via[0].URL.Hostname()) && updateHost(req.URL.Hostname()))) {
			return errors.New("unsafe redirect")
		}
		return nil
	}}
	// Allow two missed heartbeat intervals before treating the socket as stale.
	whatsmeow.KeepAliveMaxFailTime = 75 * time.Second
	client := whatsapp.NewClient(device, httpClient)
	client.SynchronousAck = true
	client.BackgroundEventCtx = ctx
	feed := &historyFeed{}
	feed.attach(client)
	// The inbox reads saved contacts and pinned settings from the protocol
	// store. Let Whatsmeow bulk-import a contact snapshot in one pass.
	client.EmitAppStateEventsOnFullSync = false
	storage := inbox.Store{DB: db}
	if err := storage.Init(ctx); err != nil {
		return fmt.Errorf("initialize inbox: %w", err)
	}
	reports := make(chan error, 8)
	report := func(err error) {
		select {
		case reports <- err:
		default:
		}
	}
	once := &whatsapp.OncePhotos{}
	handler := whatsapp.AttachInbox(ctx, client, db, once, report)
	defer func() { cancel(); client.Disconnect(); client.RemoveEventHandler(handler) }()
	err = whatsapp.ConnectWithStatus(ctx, client, func(code string) error {
		if code == "" {
			display(nil, 0)
			return nil
		}
		qr, err := qrcode.New(code, qrcode.Low)
		if err != nil {
			return err
		}
		grid := qr.Bitmap()
		bits := make([]byte, len(grid)*len(grid))
		for y, row := range grid {
			for x, black := range row {
				if black {
					bits[y*len(grid)+x] = 1
				}
			}
		}
		display(unsafe.SliceData(bits), uint32(len(grid)))
		return nil
	}, func(message string) error {
		display(nil, 0)
		sessionStatus(message)
		return nil
	})
	if err != nil {
		return err
	}
	if device.ID == nil {
		return errors.New("missing authenticated identity")
	}
	storage.Account = device.ID.String()
	return workspace(ctx, client, httpClient, storage, once, feed, reports)
}
func allowedHost(host string) bool {
	host = strings.ToLower(host)
	for _, suffix := range []string{"whatsapp.com", "whatsapp.net", "fbcdn.net"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

func updateHost(host string) bool {
	switch host {
	case "api.github.com", "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
		return true
	default:
		return false
	}
}

//go:wasmimport ctr relink
func relink()

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "Session failed:", err)
		os.Exit(1)
	}
	fmt.Println("Session closed.")
}
