package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	_ "golang.org/x/image/webp"
	"google.golang.org/protobuf/proto"
	"whats3ds/internal/inbox"
)

const mediaMax = 512 << 10
const photoMax = 1 << 20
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
	if limit, ok := r.Context().Value(mediaBudgetKey{}).(int); ok {
		if res.ContentLength > int64(limit+64) {
			res.Body.Close()
			return nil, errors.New("media exceeds preview budget")
		}
		res.Body = &boundedMediaBody{ReadCloser: res.Body, left: limit + 64}
	}
	return res, nil
}

type boundedMediaBody struct {
	io.ReadCloser
	left int
}

func (b *boundedMediaBody) ConsoleBodyLimit() int { return b.left }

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
		if len(im.GetFileSHA256()) == 32 {
			desc = &waE2E.ImageMessage{
				DirectPath: im.DirectPath, URL: im.URL, FileLength: im.FileLength, MediaKey: im.MediaKey,
				FileSHA256: im.FileSHA256, FileEncSHA256: im.FileEncSHA256,
			}
		}
	}
	if st := e.Message.GetStickerMessage(); st != nil {
		m.Kind = 2
		if b := st.GetPngThumbnail(); len(b) <= embeddedMax {
			m.Embedded = b
		}
		if !st.GetIsLottie() && st.GetFileLength() > 0 && st.GetFileLength() <= mediaMax && st.GetWidth() <= 640 && st.GetHeight() <= 640 {
			desc = &waE2E.StickerMessage{
				DirectPath: st.DirectPath, FileLength: st.FileLength, MediaKey: st.MediaKey,
				FileSHA256: st.FileSHA256, FileEncSHA256: st.FileEncSHA256,
			}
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

// RefreshEmbeddedPreview renders a visible thumbnail without a network request.
func RefreshEmbeddedPreview(ctx context.Context, s inbox.Store, key inbox.MediaKey, dst []byte) (bool, error) {
	data, err := s.EmbeddedPreview(ctx, key, embeddedMax)
	if err != nil || len(data) == 0 {
		return false, err
	}
	preview, err := inbox.PreviewInto(dst, data, 256)
	if err != nil {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return true, s.FinishMedia(ctx, key, preview, time.Now().Unix())
}

// RefreshMedia downloads and decodes one visible preview.
func RefreshMedia(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, dst []byte) error {
	return refreshMedia(ctx, c, s, key, dst, false)
}

// RefreshCompactMedia uses a smaller source budget while history is retained.
// On failure the caller can retry with the regular budget after the import.
func RefreshCompactMedia(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, dst []byte) error {
	return refreshMedia(ctx, c, s, key, dst, true)
}

func refreshMedia(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, dst []byte, compact bool) error {
	m, err := s.Media(ctx, key)
	if err != nil || m.Kind == 0 || len(m.Preview) > 0 {
		return err
	}
	if !m.PreviewDue(time.Now().Unix()) {
		return nil
	}
	checked := time.Now().Unix()
	maxSide := inbox.MaxPreviewSourceSide
	if compact {
		maxSide = 512
	}
	var preview []byte
	if len(m.Embedded) > 0 {
		preview, err = inbox.PreviewInto(dst, m.Embedded, maxSide)
	}
	if len(preview) == 0 && len(m.Descriptor) > 0 {
		type boundedDownload interface {
			whatsmeow.DownloadableMessage
			proto.Message
			GetFileLength() uint64
		}
		var message boundedDownload
		limit := mediaMax
		switch m.Kind {
		case 1:
			message = &waE2E.ImageMessage{}
			limit = photoMax
		case 2:
			message = &waE2E.StickerMessage{}
		}
		if compact {
			limit = min(limit, 128<<10)
		}
		if message != nil {
			if err = proto.Unmarshal(m.Descriptor, message); err == nil && message.GetFileLength() > 0 && message.GetFileLength() <= uint64(limit) {
				var data []byte
				download, cancel := context.WithTimeout(ctx, 12*time.Second)
				data, err = c.Download(context.WithValue(download, mediaBudgetKey{}, limit), message)
				cancel()
				if err != nil && !errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) && !errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) {
					checked = -time.Now().Add(30 * time.Second).Unix()
				}
				if err == nil && len(data) <= limit {
					if m.Kind == 2 {
						preview, err = inbox.StickerPreviewInto(dst, data, maxSide)
					} else {
						preview, err = inbox.PreviewInto(dst, data, maxSide)
					}
				}
			}
		}
	}
	// Negative cache prevents repeated retries on expired or unsupported media.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if compact && len(preview) == 0 {
		// A short turn cannot decide whether the regular download will work.
		return errors.New("preview needs the regular media budget")
	}
	return s.FinishMedia(ctx, key, preview, checked)
}

const fullPhotoMax = 2 << 20

var ErrNoPhoto = errors.New("no original or preview available")

// OpenPhoto only reads the media record. Original and fallback pixels are
// released with the viewer and are never written back to the database.
func OpenPhoto(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, lowMemory bool, decode func(context.Context, []byte, int) (inbox.ViewerImage, error)) (inbox.ViewerImage, error) {
	descriptor, outgoing, sender, err := s.ImageDescriptor(ctx, key)
	pixelLimit := 2 * 1024 * 1024
	if lowMemory {
		pixelLimit = 640 * 640
	}
	var photo waE2E.ImageMessage
	if err == nil && len(descriptor) > 0 && proto.Unmarshal(descriptor, &photo) == nil {
		if photo.GetViewOnce() {
			return inbox.ViewerImage{}, ErrNoPhoto
		}
		if c != nil && c.IsConnected() && c.IsLoggedIn() && photo.GetFileLength() <= fullPhotoMax {
			image, err := downloadViewerPhoto(ctx, c, key, &photo, outgoing, sender, pixelLimit, decode)
			if err == nil {
				return image, nil
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return inbox.ViewerImage{}, err
	}
	media, err := s.Media(ctx, key)
	if err == nil && media.Kind == 1 {
		if image, err := inbox.ViewerFromPreview(media.Preview); err == nil {
			return image, nil
		}
		if len(media.Embedded) > 0 {
			if image, err := decode(ctx, media.Embedded, pixelLimit); err == nil {
				image.Preview = true
				return image, nil
			}
		}
	}
	return inbox.ViewerImage{}, ErrNoPhoto
}

func downloadViewerPhoto(ctx context.Context, c *whatsmeow.Client, key inbox.MediaKey, photo *waE2E.ImageMessage, outgoing bool, sender string, pixelLimit int, decode func(context.Context, []byte, int) (inbox.ViewerImage, error)) (inbox.ViewerImage, error) {
	if photo.GetDirectPath() == "" {
		if location, err := url.Parse(photo.GetURL()); err == nil && location.Scheme == "https" &&
			strings.HasSuffix(location.Hostname(), ".whatsapp.net") && location.Path != "" {
			photo.DirectPath = new(location.RequestURI())
		}
	}
	// A download can exceed the length declared in the message after re-upload.
	// Enforce the console cap on the actual response and verify WhatsApp's hashes.
	ctx = context.WithValue(ctx, mediaBudgetKey{}, fullPhotoMax)
	data, err := c.Download(ctx, photo)
	if errors.Is(err, whatsmeow.ErrNoURLPresent) || errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith403) || errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) || errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) {
		if path := renewedPhotoPath(ctx, c, key, photo.GetMediaKey(), outgoing, sender); path != "" {
			photo.DirectPath = &path
			data, err = c.Download(ctx, photo)
		}
	}
	if err != nil {
		var httpErr whatsmeow.DownloadHTTPError
		switch {
		case errors.As(err, &httpErr):
			fmt.Printf("Original photo download failed: HTTP %d\n", httpErr.Response.StatusCode)
		case errors.Is(err, context.DeadlineExceeded):
			fmt.Println("Original photo download timed out")
		case errors.Is(err, whatsmeow.ErrNoURLPresent):
			fmt.Println("Original photo has no download path")
		default:
			fmt.Printf("Original photo download failed: %T\n", err)
		}
		return inbox.ViewerImage{}, err
	}
	defer clear(data)
	if len(data) > fullPhotoMax {
		return inbox.ViewerImage{}, ErrNoPhoto
	}
	image, err := decode(ctx, data, pixelLimit)
	if err != nil {
		fmt.Println("Original photo decode failed")
	}
	return image, err
}

// Group retries need the original participant as well as the chat.
func renewedPhotoPath(parent context.Context, c *whatsmeow.Client, key inbox.MediaKey, mediaKey []byte, outgoing bool, sender string) string {
	chat, err := types.ParseJID(key.JID)
	if err != nil || !supported(chat) || len(mediaKey) != 32 {
		return ""
	}
	source := types.MessageSource{Chat: chat, IsFromMe: outgoing, IsGroup: chat.Server == types.GroupServer}
	if source.IsGroup {
		source.Sender, err = types.ParseJID(sender)
		if outgoing && c.Store.ID != nil {
			source.Sender = c.Store.ID.ToNonAD()
		}
		if source.Sender.IsEmpty() || !supported(source.Sender) {
			return ""
		}
	}
	ctx, stop := context.WithTimeout(parent, 20*time.Second)
	defer stop()
	reply := make(chan *events.MediaRetry, 1)
	handler := c.AddEventHandler(func(raw any) {
		if evt, ok := raw.(*events.MediaRetry); ok && evt.MessageID == key.ID {
			select {
			case reply <- evt:
			default:
			}
		}
	})
	defer c.RemoveEventHandler(handler)
	info := &types.MessageInfo{ID: key.ID, MessageSource: source}
	if err := c.SendMediaRetryReceipt(ctx, info, mediaKey); err != nil {
		return ""
	}
	select {
	case evt := <-reply:
		result, err := whatsmeow.DecryptMediaRetryNotification(evt, mediaKey)
		if err == nil && result.GetResult() == waMmsRetry.MediaRetryNotification_SUCCESS &&
			strings.HasPrefix(result.GetDirectPath(), "/") {
			return result.GetDirectPath()
		}
	case <-ctx.Done():
	}
	return ""
}
