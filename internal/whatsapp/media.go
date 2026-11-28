package whatsapp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	_ "golang.org/x/image/webp"
	"google.golang.org/protobuf/proto"
	"whats3ds/internal/inbox"
)

const mediaMax = 512 << 10
const descriptorMax = 16 << 10
const embeddedMax = 64 << 10

type mediaBudgetKey struct{}

// The protocol also downloads history using this HTTP client. Limit only
// explicitly marked preview requests, never truncate protocol sync payloads.
type MediaBudgetTransport struct{ Base http.RoundTripper }

func (t MediaBudgetTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := t.Base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if r.Context().Value(mediaBudgetKey{}) != nil {
		if res.ContentLength > mediaMax+64 {
			res.Body.Close()
			return nil, errors.New("media exceeds preview budget")
		}
		res.Body = &boundedMediaBody{ReadCloser: res.Body, left: mediaMax + 64}
	}
	return res, nil
}

type boundedMediaBody struct {
	io.ReadCloser
	left int
}

func (b *boundedMediaBody) Read(p []byte) (int, error) {
	if b.left == 0 {
		var extra [1]byte
		n, err := b.ReadCloser.Read(extra[:])
		if n > 0 {
			return 0, errors.New("media exceeds preview budget")
		}
		return 0, err
	}
	if len(p) > b.left {
		p = p[:b.left]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= n
	return n, err
}

func captureMedia(ctx context.Context, s inbox.Store, q inbox.Execer, e *events.Message) error {
	if e.IsViewOnce || e.IsEphemeral || e.Message == nil {
		return nil
	}
	var m inbox.Media
	var desc proto.Message
	if im := e.Message.GetImageMessage(); im != nil && !im.GetViewOnce() {
		m.Kind = 1
		if b := im.GetJPEGThumbnail(); len(b) <= embeddedMax {
			m.Embedded = b
		}
		if n := im.GetFileLength(); n > 0 && n <= mediaMax && im.GetWidth() <= 640 && im.GetHeight() <= 640 {
			desc = im
		}
	}
	if st := e.Message.GetStickerMessage(); st != nil {
		m.Kind = 2
		if b := st.GetPngThumbnail(); len(b) <= embeddedMax {
			m.Embedded = b
		}
		if !st.GetIsAnimated() && !st.GetIsLottie() && st.GetFileLength() > 0 && st.GetFileLength() <= mediaMax && st.GetWidth() <= 640 && st.GetHeight() <= 640 {
			desc = st
		}
	}

	if desc != nil && proto.Size(desc) <= descriptorMax {
		m.Descriptor, _ = proto.Marshal(desc)
	}
	if m.Kind == 0 {
		return nil
	}
	return s.SaveMedia(ctx, q, inbox.MediaKey{JID: e.Info.Chat.ToNonAD().String(), ID: e.Info.ID}, m)
}

func RefreshMedia(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey) error {
	m, err := s.Media(ctx, key)
	if err != nil || m.Kind == 0 || len(m.Preview) > 0 {
		return err
	}
	if m.Checked > 0 && time.Now().Unix()-m.Checked < 3600 {
		return nil
	}
	var preview []byte
	if len(m.Embedded) > 0 {
		preview, err = inbox.Preview(m.Embedded)
	}
	if len(preview) == 0 && len(m.Descriptor) > 0 {
		type boundedDownload interface {
			whatsmeow.DownloadableMessage
			proto.Message
			GetFileLength() uint64
		}
		var message boundedDownload
		switch m.Kind {
		case 1:
			message = &waE2E.ImageMessage{}
		case 2:
			message = &waE2E.StickerMessage{}
		}
		if message != nil {
			if err = proto.Unmarshal(m.Descriptor, message); err == nil && message.GetFileLength() > 0 && message.GetFileLength() <= mediaMax {
				var data []byte
				data, err = c.Download(context.WithValue(ctx, mediaBudgetKey{}, true), message)
				if err == nil && len(data) <= mediaMax {
					preview, err = inbox.Preview(data)
				}
			}
		}
	}
	// Negative cache prevents repeated retries on expired or unsupported media.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.FinishMedia(ctx, key, preview, time.Now().Unix())
}
