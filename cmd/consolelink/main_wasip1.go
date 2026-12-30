//go:build wasip1

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/maphash"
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
	"go.mau.fi/whatsmeow/appstate"
	waSocket "go.mau.fi/whatsmeow/socket"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types/events"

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

//go:wasmimport ctr resetnetwork
func resetNetwork() int32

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
			delay = min(socketPoll(), delay*2)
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
func nativeMemoryBudget() uint32

func guestMemoryReservation() (initial, reserved uint32) {
	pages := nativeMemoryBudget()
	return pages >> 16, pages & 0xffff
}

func guestMemoryTarget(initial, reserved uint32) (limit int64, gc int) {
	limit, gc = 10<<20, 30
	switch {
	case reserved >= 640:
		limit, gc = 16<<20, 55
	case reserved >= 576:
		limit, gc = 15<<20, 45
	case reserved < 384:
		gc = 20
	}
	// The static guest image already occupies the initial pages. Leave room
	// for two 512 KiB Go spans so small allocations don't hit the hard ceiling.
	if reserved > initial {
		capacity := int64(reserved-initial) << 16
		limit = min(limit, max(1<<20, capacity-(2<<20)))
	}
	return limit, gc
}

// Retry incomplete snapshots in the background. A manual refresh checks for
// changes from the saved version once each collection has been imported.
func syncChatSettings(ctx context.Context, client *whatsmeow.Client, storage inbox.Store, manual bool) error {
	pins, pinErr := storage.PinsSynced(ctx)
	stickers, stickerErr := storage.StickersSynced(ctx)
	contacts, contactErr := storage.ContactsSynced(ctx)
	result := errors.Join(pinErr, stickerErr, contactErr)
	if result != nil {
		return result
	}
	if manual || !pins || !stickers {
		err := syncAppState(ctx, client, appstate.WAPatchRegularLow, !pins || !stickers)
		if err == nil {
			err = errors.Join(storage.MarkPinsSynced(ctx), storage.MarkStickersSynced(ctx))
			if err == nil {
				var favorites, recent int
				_ = storage.DB.QueryRowContext(ctx, `SELECT count(*) FROM ui_favorite_stickers WHERE account=? AND descriptor IS NOT NULL`, storage.Account).Scan(&favorites)
				_ = storage.DB.QueryRowContext(ctx, `SELECT count(*) FROM ui_recent_stickers WHERE account=?`, storage.Account).Scan(&recent)
				fmt.Printf("Sticker catalog synced: favorites=%d recent=%d\n", favorites, recent)
			}
		}
		result = errors.Join(result, err)
	}
	if manual || !contacts {
		err := syncAppState(ctx, client, appstate.WAPatchCriticalUnblockLow, !contacts)
		if err == nil {
			err = storage.MarkContactsSynced(ctx)
		}
		result = errors.Join(result, err)
	}
	return result
}

func syncDeletedChats(ctx context.Context, client *whatsmeow.Client, storage inbox.Store) error {
	synced, err := storage.DeletionsSynced(ctx)
	if err != nil {
		return err
	}
	if err := syncAppState(ctx, client, appstate.WAPatchRegularHigh, !synced); err != nil {
		return err
	}
	return storage.MarkDeletionsSynced(ctx)
}

func syncAppState(ctx context.Context, client *whatsmeow.Client, name appstate.WAPatchName, full bool) error {
	work, stop := context.WithTimeout(ctx, 150*time.Second)
	defer stop()
	fmt.Printf("Syncing %s (snapshot=%t)\n", name, full)
	if err := client.FetchAppState(work, name, full, false); err != nil {
		return fmt.Errorf("%s sync: %w", name, err)
	}
	fmt.Printf("Synced %s\n", name)
	return nil
}

func run() (result error) {
	initial, reserved := guestMemoryReservation()
	limit, gc := guestMemoryTarget(initial, reserved)
	debug.SetMemoryLimit(limit)
	debug.SetGCPercent(gc)
	fmt.Printf("Go memory target=%d bytes (initial=%d reserved=%d pages)\n", limit, initial, reserved)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	transport := &http.Transport{
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 30 * time.Second,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("plain HTTP disabled")
		},
		DialTLSContext: dialConsoleTLS,
	}
	defer transport.CloseIdleConnections()
	checkRedirect := func(req *http.Request, via []*http.Request) error {
		if len(via) == 0 || len(via) >= 5 || req.URL.Scheme != "https" || !(allowedHost(req.URL.Hostname()) || (updateHost(via[0].URL.Hostname()) && updateHost(req.URL.Hostname()))) {
			return errors.New("unsafe redirect")
		}
		return nil
	}
	httpClient := &http.Client{Transport: whatsapp.MediaBudgetTransport{Base: transport}, CheckRedirect: checkRedirect}
	photoTransport := transport.Clone()
	photoTransport.DisableKeepAlives = false
	photoTransport.MaxConnsPerHost = 1
	photoTransport.MaxIdleConns = 1
	photoTransport.IdleConnTimeout = 8 * time.Second
	defer photoTransport.CloseIdleConnections()
	photoClient := &http.Client{Transport: whatsapp.MediaBudgetTransport{Base: photoTransport}, CheckRedirect: checkRedirect}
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
	updateFilename := updatePackageName()
	update := updateCheck{pending: true}
	if device.ID == nil && updateFilename != "" {
		var installing bool
		update, installing = startupUpdate(ctx, httpClient, updateFilename)
		transport.CloseIdleConnections()
		if installing {
			return nil
		}
		deadline := time.Now().Add(20 * time.Second)
		for {
			state := resetNetwork()
			if state > 0 {
				break
			}
			if state < 0 || time.Now().After(deadline) {
				return errors.New("could not restart Wi-Fi after checking for updates")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	var version [3]uint32
	for i, part := range versionParts(appVersion) {
		version[i] = uint32(part)
	}
	store.SetOSInfo("Whats3DS", version)
	// Keep the first download useful on the original console’s memory budget.
	history := store.DeviceProps.HistorySyncConfig
	history.InlineInitialPayloadInE2EeMsg = new(false)
	history.RecentSyncDaysLimit = new(uint32(inbox.HistoryRetentionDays))
	history.FullSyncDaysLimit = new(uint32(inbox.HistoryRetentionDays))
	history.FullSyncSizeMbLimit = new(uint32(3))
	history.InitialSyncMaxMessagesPerChat = new(uint32(24))
	history.ThumbnailSyncDaysLimit = new(uint32(inbox.HistoryRetentionDays))
	history.OnDemandReady = new(true)
	history.SupportInlineContacts = new(true)
	// Allow two missed heartbeat intervals before treating the socket as stale.
	whatsmeow.KeepAliveMaxFailTime = 75 * time.Second
	client := whatsapp.NewClient(device, httpClient)
	client.SynchronousAck = true
	ctx, stopSession := context.WithCancelCause(ctx)
	defer stopSession(nil)
	client.BackgroundEventCtx = ctx
	var health transportHealth
	client.ConsoleHeartbeat = health.heartbeat
	client.ConsoleRetryDelay = health.retry
	var logMu sync.Mutex
	var lastAuth, lastDisconnect, lastPassive, lastRetry time.Time
	logState := func(last *time.Time, state string) {
		logMu.Lock()
		defer logMu.Unlock()
		if time.Since(*last) >= 30*time.Second {
			fmt.Println("Session:", state)
			*last = time.Now()
		}
	}
	client.ConsolePassiveResult = func(ok bool) {
		if !ok {
			logState(&lastPassive, "post-login active mode failed")
		}
	}
	watch := client.AddEventHandler(func(event any) {
		if err := whatsapp.SessionFailure(event); err != nil {
			fmt.Println("Session:", err)
			stopSession(err)
			return
		}
		switch event.(type) {
		case *events.Connected:
			health.connected()
			logState(&lastAuth, "authenticated")
		case *events.Disconnected:
			logState(&lastDisconnect, "transport disconnected")
		}
	})
	defer client.RemoveEventHandler(watch)
	defer func() {
		if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			result = cause
		}
		if errors.Is(result, whatsapp.ErrRevoked) {
			if !device.Deleted {
				if err := device.Delete(context.Background()); err != nil {
					result = errors.New("Cannot clear revoked device. Check the SD card.")
					return
				}
			}
			relink()
			result = nil
		}
	}()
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
	feed.alerts.seed = maphash.MakeSeed()
	handler := whatsapp.AttachInbox(ctx, client, db, once, report, func(jid string, e *events.Message, start time.Time, wait time.Duration) {
		feed.delivery.committed(e, start, wait)
		if flags := notifyFlags(); flags != 0 {
			preview := ""
			if flags&2 != 0 {
				preview = previewText(e)
			}
			feed.alerts.add(jid, preview, time.Now())
		}
	})
	defer func() { cancel(); client.Disconnect(); client.RemoveEventHandler(handler) }()
	client.AutoReconnectHook = func(err error) bool {
		logState(&lastRetry, "reconnect failed")
		if ctx.Err() != nil {
			return false
		}
		var failure connectError
		if errors.As(err, &failure) && !retryableTLS(err) {
			report(failure)
			return false
		}
		return true
	}
	if device.ID == nil {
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
	} else {
		client.InitialAutoReconnect = true
		go func() {
			if err := client.ConnectContext(ctx); err != nil && ctx.Err() == nil {
				var failure connectError
				if errors.As(err, &failure) {
					report(failure)
				} else {
					report(errors.New("Waiting for network..."))
				}
			}
		}()
	}
	if device.ID == nil {
		return errors.New("missing authenticated identity")
	}
	storage.Account = device.ID.String()
	sessionStatus("Opening conversations...")
	return workspace(ctx, client, httpClient, photoClient, storage, once, feed, reports, updateFilename, update)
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
		var httpErr waSocket.ErrWithStatusCode
		var tlsErr connectError
		switch {
		case errors.As(err, &httpErr):
			fmt.Fprintf(os.Stderr, "WhatsApp connection rejected (HTTP %d).\n", httpErr.StatusCode)
		case errors.As(err, &tlsErr):
			fmt.Fprintln(os.Stderr, tlsErr)
		default:
			fmt.Fprintln(os.Stderr, "Session failed:", err)
		}

		os.Exit(1)
	}
	fmt.Println("Session closed.")
}
