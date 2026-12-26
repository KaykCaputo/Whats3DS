package whatsapp

import (
	"context"
	"errors"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"whats3ds/internal/inbox"
)

const ViewOncePhoto = "[View-once photo]"

type oncePhoto struct {
	chat, sender types.JID
	image        *waE2E.ImageMessage
}

// OncePhotos keeps a small number of live envelopes for the current session.
// Neither the image nor its download information is written to the SD card.
type OncePhotos struct {
	mu     sync.Mutex
	photos map[string]oncePhoto
}

func (o *OncePhotos) Remember(e *events.Message) {
	if e.Info.IsFromMe || !isViewOnce(e) {
		return
	}
	im := e.Message.GetImageMessage()
	if im == nil || im.GetFileLength() == 0 || im.GetFileLength() > mediaMax ||
		im.GetWidth() > 1280 || im.GetHeight() > 1280 || im.GetWidth()*im.GetHeight() > 1024*1024 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.photos == nil || len(o.photos) >= 8 {
		o.photos = make(map[string]oncePhoto, 8)
	}
	o.photos[e.Info.ID] = oncePhoto{e.Info.Chat, e.Info.Sender, im}
}

func isViewOnce(e *events.Message) bool {
	return e.IsViewOnce || e.Message.GetImageMessage().GetViewOnce() || e.Message.GetVideoMessage().GetViewOnce()
}

func (o *OncePhotos) Available(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.photos[id].image != nil
}

func (o *OncePhotos) Forget(id string) {
	o.mu.Lock()
	delete(o.photos, id)
	o.mu.Unlock()
}

func (o *OncePhotos) Open(ctx context.Context, c *whatsmeow.Client, s inbox.Store, id string) ([]byte, error) {
	o.mu.Lock()
	p, ok := o.photos[id]
	o.mu.Unlock()
	if !ok {
		return nil, errors.New("view-once photo unavailable")
	}
	if used, err := s.OnceOpened(ctx, id); err != nil || used {
		return nil, errors.New("view-once photo already opened or unavailable")
	}
	data, err := c.Download(context.WithValue(ctx, mediaBudgetKey{}, int(p.image.GetFileLength())), p.image)
	if err != nil {
		return nil, err
	}
	defer clear(data)
	preview, err := inbox.Preview(data)
	if err != nil || !o.Available(id) {
		return nil, errors.New("view-once photo unavailable")
	}
	first, err := s.MarkOnceOpened(ctx, id)
	o.Forget(id)
	if err != nil || !first {
		return nil, errors.New("view-once photo already opened or unavailable")
	}
	if err := c.MarkRead(ctx, []types.MessageID{id}, time.Now(), p.chat, p.sender, types.ReceiptTypePlayed); err != nil {
		return nil, err
	}
	return preview, nil
}
