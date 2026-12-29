// Package whatsapp connects a device store to the WhatsApp linked-device service.
package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types/events"
)

func NewClient(device *store.Device, httpClient *http.Client) *whatsmeow.Client {
	client := whatsmeow.NewClient(device, nil)
	client.EnableAutoReconnect = true
	client.EmitAppStateEventsOnFullSync = true
	if httpClient != nil {
		client.SetPreLoginHTTPClient(httpClient)
		client.SetWebsocketHTTPClient(httpClient)
		client.SetMediaHTTPClient(httpClient)
	}
	return client
}

// Link is a short-lived desktop pairing diagnostic.
func Link(ctx context.Context, device *store.Device, httpClient *http.Client, show func(string) error) error {
	client := NewClient(device, httpClient)
	defer client.Disconnect()
	return Connect(ctx, client, show)
}

// Connect waits for authentication and leaves the socket open for messaging.
func Connect(ctx context.Context, client *whatsmeow.Client, show func(string) error) error {
	return ConnectWithStatus(ctx, client, show, func(string) error { return nil })
}

var ErrRevoked = errors.New("device unlinked")

func SessionFailure(event any) error {
	switch event.(type) {
	case *events.LoggedOut:
		return ErrRevoked
	case *events.StreamReplaced:
		return errors.New("session replaced by another connection")
	case *events.ClientOutdated:
		return errors.New("WhatsApp client version rejected")
	case *events.TemporaryBan:
		return errors.New("WhatsApp temporarily restricted this device")
	}
	return nil
}

// ConnectWithStatus reports post-pairing progress without logging private data.
func ConnectWithStatus(ctx context.Context, client *whatsmeow.Client, show func(string) error, status func(string) error) error {
	connected := make(chan struct{}, 1)
	failures := make(chan error, 1)
	fail := func(err error) {
		select {
		case failures <- err:
		default:
		}
	}
	revoked := make(chan struct{}, 1)
	handler := client.AddEventHandler(func(event any) {
		switch e := event.(type) {
		case *events.Connected:
			select {
			case connected <- struct{}{}:
			default:
			}
		case *events.ConnectFailure:
			fail(fmt.Errorf("server rejected login (code %d)", int(e.Reason)))
		case *events.ClientOutdated:
			fail(errors.New("WhatsApp client version rejected"))
		case *events.TemporaryBan:
			fail(errors.New("WhatsApp temporarily restricted this device"))
		case *events.StreamReplaced:
			fail(errors.New("session replaced by another connection"))
		case *events.LoggedOut:
			select {
			case revoked <- struct{}{}:
			default:
			}
		}
	})
	defer client.RemoveEventHandler(handler)
	timer := time.NewTimer(4 * time.Minute)
	defer timer.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	lastStatus := ""
	update := func(message string) error {
		if message == lastStatus {
			return nil
		}
		lastStatus = message
		return status(message)
	}
	qrCtx, qrCancel := context.WithCancel(ctx)
	defer qrCancel()
	var qr <-chan whatsmeow.QRChannelItem
	var err error
	if client.Store.ID == nil {
		qr, err = client.GetQRChannel(qrCtx)
		if err != nil {
			return err
		}
	}
	defer show("")
	if qr == nil {
		if err := update("Restoring saved session..."); err != nil {
			return err
		}
	}
	if err = client.ConnectContext(ctx); err != nil {
		return err
	}
	for {
		select {
		case <-timer.C:
			if qr == nil {
				return fmt.Errorf("session initialization timed out: %s", lastStatus)
			}
			return errors.New("QR authentication timed out")
		case err := <-failures:
			return err
		case <-ticker.C:
			if qr != nil {
				continue
			}
			message := "Waiting for secure reconnect..."
			if client.IsLoggedIn() {
				message = "Authenticated; preparing encryption keys and session..."
			} else if client.IsConnected() {
				message = "Connected; waiting for server authentication..."
			}
			if err := update(message); err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		case <-revoked:
			return ErrRevoked
		case <-connected:
			return update("Connected; opening conversations...")
		case item, ok := <-qr:
			if !ok {
				return errors.New("pairing channel closed before confirmation")
			}
			switch item.Event {
			case whatsmeow.QRChannelEventCode:
				if err := show(item.Code); err != nil {
					return err
				}
			case whatsmeow.QRChannelSuccess.Event:
				if err := show(""); err != nil {
					return err
				}
				qr = nil
				// Pairing and authenticated reconnect are separate phases.
				timer.Reset(4 * time.Minute)
				if err := update("QR accepted; restoring authenticated connection..."); err != nil {
					return err
				}
			default:
				if item.Error != nil {
					return item.Error
				}
				return fmt.Errorf("pairing stopped (%s)", item.Event)
			}
		}
	}
}
