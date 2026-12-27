package whatsapp

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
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
	"google.golang.org/protobuf/proto"
	"whats3ds/internal/inbox"
)

const mediaMax = 512 << 10
const photoMax = 1 << 20
const descriptorMax = 16 << 10
const embeddedMax = 64 << 10

var errMediaBudget = errors.New("media exceeds console download budget")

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
			return nil, errMediaBudget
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
			return 0, errMediaBudget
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

func captureMedia(ctx context.Context, s inbox.Store, q inbox.Execer, e *events.Message, historical bool) error {
	if isViewOnce(e) || e.IsEphemeral || e.Message == nil {
		return nil
	}
	var m inbox.Media
	var desc proto.Message
	if im := e.Message.GetImageMessage(); im != nil && !im.GetViewOnce() {
		m.Kind = 1
		if b := im.GetJPEGThumbnail(); len(b) <= embeddedMax {
			m.Embedded = b
		}
		if len(im.GetMediaKey()) == 32 || len(im.GetFileSHA256()) == 32 {
			desc = &waE2E.ImageMessage{
				DirectPath: im.DirectPath, URL: im.URL, FileLength: im.FileLength, MediaKey: im.MediaKey,
				FileSHA256: im.FileSHA256, FileEncSHA256: im.FileEncSHA256,
			}
		}
	}
	if v := e.Message.GetVideoMessage(); v != nil {
		m.Kind = inbox.VideoKind
		if b := v.GetJPEGThumbnail(); len(b) <= embeddedMax {
			m.Embedded = b
		}
		desc = &waE2E.VideoMessage{
			DirectPath: v.DirectPath, URL: v.URL, FileLength: v.FileLength, MediaKey: v.MediaKey,
			FileSHA256: v.FileSHA256, FileEncSHA256: v.FileEncSHA256, Mimetype: v.Mimetype,
			Width: v.Width, Height: v.Height, Seconds: v.Seconds,
		}
	}
	if st := e.Message.GetStickerMessage(); st != nil {
		m.Kind = 2
		if b := st.GetPngThumbnail(); len(b) <= embeddedMax {
			m.Embedded = b
		}
		if !st.GetIsLottie() && st.GetFileLength() <= mediaMax &&
			st.GetWidth() <= inbox.MaxPreviewSourceSide && st.GetHeight() <= inbox.MaxPreviewSourceSide {
			desc = &waE2E.StickerMessage{
				DirectPath: st.DirectPath, URL: st.URL, FileLength: st.FileLength, MediaKey: st.MediaKey,
				FileSHA256: st.FileSHA256, FileEncSHA256: st.FileEncSHA256,
				IsAnimated: st.IsAnimated, FirstFrameLength: st.FirstFrameLength,
				FirstFrameSidecar: st.FirstFrameSidecar, Audio: st.Audio,
			}
		}
	}

	if audio := e.Message.GetAudioMessage(); audio != nil {
		m.Kind = 3
		desc = &waE2E.AudioMessage{
			DirectPath: audio.DirectPath, URL: audio.URL, FileLength: audio.FileLength, MediaKey: audio.MediaKey,
			FileSHA256: audio.FileSHA256, FileEncSHA256: audio.FileEncSHA256,
			Mimetype: audio.Mimetype, Seconds: audio.Seconds, PTT: audio.PTT,
		}
	}

	if desc != nil && proto.Size(desc) <= descriptorMax {
		m.Descriptor, _ = proto.Marshal(desc)
	}
	if m.Kind == 0 {
		return nil
	}
	key := inbox.MediaKey{JID: e.Info.Chat.ToNonAD().String(), ID: e.Info.ID}
	if historical {
		return s.ImportMedia(ctx, q, key, m)
	}
	return s.SaveMedia(ctx, q, key, m)
}

// PreviewDecoder writes one thumbnail into the caller's fixed output buffer.
type PreviewDecoder func(dst, data []byte, maxSide int, sticker bool) ([]byte, error)

func decodePreview(dst, data []byte, maxSide int, sticker bool) ([]byte, error) {
	if sticker {
		return inbox.StickerPreviewInto(dst, data, maxSide)
	}
	return inbox.PreviewInto(dst, data, maxSide)
}

// RefreshEmbeddedPreview renders a visible thumbnail without a network request.
func RefreshEmbeddedPreview(ctx context.Context, s inbox.Store, key inbox.MediaKey, dst []byte) (bool, error) {
	return RefreshEmbeddedPreviewWithDecoder(ctx, s, key, dst, decodePreview)
}

func RefreshEmbeddedPreviewWithDecoder(ctx context.Context, s inbox.Store, key inbox.MediaKey, dst []byte, decode PreviewDecoder) (bool, error) {
	m, err := s.Media(ctx, key)
	if err != nil || len(m.Preview) > 0 || len(m.Embedded) == 0 || len(m.Embedded) > embeddedMax {
		return false, err
	}
	preview, err := decode(dst, m.Embedded, 256, m.Kind == 2)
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
	return RefreshMediaWithDecoder(ctx, c, s, key, dst, false, decodePreview)
}

// RefreshCompactMedia uses a smaller source budget while history is retained.
// On failure the caller can retry with the regular budget after the import.
func RefreshCompactMedia(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, dst []byte) error {
	return RefreshMediaWithDecoder(ctx, c, s, key, dst, true, decodePreview)
}

func RefreshMediaWithDecoder(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, dst []byte, compact bool, decode PreviewDecoder) error {
	return refreshMedia(ctx, c, s, key, dst, compact, decode, nil)
}

// RefreshDiskMedia uses an SD-backed thumbnail decoder for original photos.
// Stickers still use the bounded WebP download and decoder.
func RefreshDiskMedia(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, dst []byte, decode PreviewDecoder, photo func(context.Context) error) error {
	return refreshMedia(ctx, c, s, key, dst, false, decode, photo)
}

func refreshMedia(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, dst []byte, compact bool, decode PreviewDecoder, photo func(context.Context) error) error {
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
		preview, err = decode(dst, m.Embedded, maxSide, m.Kind == 2)
	}
	if len(preview) == 0 && len(m.Descriptor) > 0 {
		type boundedDownload interface {
			whatsmeow.DownloadableMessage
			proto.Message
			GetFileLength() uint64
			GetURL() string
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
			limit = min(limit, 64<<10)
		}
		useBuffer := true
		if m.Kind == 1 && photo != nil {
			err = photo(ctx)
			useBuffer = errors.Is(err, ErrPhotoLegacySource) || errors.Is(err, ErrPhotoDecode)
			limit = min(limit, mediaMax)
			if err == nil {
				preview = dst
			}
		}
		if useBuffer && message != nil && ctx.Err() == nil {
			if err = proto.Unmarshal(m.Descriptor, message); err == nil && message.GetFileLength() <= uint64(limit) {
				var data []byte
				timeout := 12 * time.Second
				if m.Kind == 2 {
					timeout = 18 * time.Second
				}
				download, cancel := context.WithTimeout(ctx, timeout)
				download = context.WithValue(download, mediaBudgetKey{}, limit)
				if sticker, ok := message.(*waE2E.StickerMessage); ok {
					if cached, _ := s.StickerThumbnail(download, sticker.GetFileSHA256()); len(cached) == len(dst) {
						copy(dst, cached)
						preview = dst
					} else {
						data, err = DownloadSticker(download, c, s, key, sticker)
					}
				} else {
					data, err = downloadMediaSource(download, c, message)
				}
				cancel()
				if err != nil && !errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) && !errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) {
					checked = -time.Now().Add(30 * time.Second).Unix()
				}
				if err == nil && len(data) > 0 && len(data) <= limit {
					preview, err = decode(dst, data, maxSide, m.Kind == 2)
					clear(data)
					if err == nil && m.Kind == 2 {
						sticker := message.(*waE2E.StickerMessage)
						_ = s.SaveStickerThumbnail(ctx, sticker.GetFileSHA256(), preview, time.Now().UnixMilli())
					}
				}
				if m.Kind == 2 && err != nil && ctx.Err() == nil {
					_, detail := StickerDownloadStatus(err)
					fmt.Printf("Chat sticker preview: %s (animated=%t, sound=%t)\n", detail, message.(*waE2E.StickerMessage).GetIsAnimated(), message.(*waE2E.StickerMessage).GetAudioMessage() != nil)
				}
			}
		}
	}
	if len(preview) == 0 && err != nil && len(m.Descriptor) > 0 {
		delay := 45 * time.Second
		if photoSourceMissing(err) || errors.Is(err, ErrPhotoDecode) {
			delay = 3 * time.Minute
		}
		checked = -time.Now().Add(delay).Unix()
		if m.Kind == 1 && !compact && ctx.Err() == nil {
			_, detail := StickerDownloadStatus(err)
			fmt.Printf("Chat photo preview: %s\n", detail)
		}
	}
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

// ErrPhotoDecode identifies an original that downloaded but could not be decoded.
var ErrPhotoDecode = errors.New("cannot decode original photo")

// ErrPhotoTooLarge identifies a photo above the console's download limit.
var ErrPhotoTooLarge = errors.New("original photo exceeds download limit")

// OpenPhoto only reads the media record. Original and fallback pixels are
// released with the viewer and are never written back to the database.
func OpenPhoto(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, lowMemory bool, decode func(context.Context, []byte, int) (inbox.ViewerImage, error)) (inbox.ViewerImage, error) {
	pixelLimit := 2 * 1024 * 1024
	if lowMemory {
		pixelLimit = 640 * 640
	}
	data, originalErr := DownloadOriginalPhoto(ctx, c, s, key)
	if originalErr == nil {
		image, err := decode(ctx, data, pixelLimit)
		clear(data)
		if err == nil {
			return image, nil
		}
		fmt.Printf("Original photo decode failed: %v\n", err)
		originalErr = ErrPhotoDecode
	}
	return PhotoPreview(ctx, s, key, pixelLimit, decode, originalErr)
}

// PhotoPreview keeps the original error while showing an available thumbnail.
func PhotoPreview(ctx context.Context, s inbox.Store, key inbox.MediaKey, pixelLimit int, decode func(context.Context, []byte, int) (inbox.ViewerImage, error), originalErr error) (inbox.ViewerImage, error) {
	if err := ctx.Err(); err != nil {
		return inbox.ViewerImage{}, err
	}
	media, err := s.Media(ctx, key)
	if err == nil && media.Kind == 1 {
		if image, err := inbox.ViewerFromPreview(media.Preview); err == nil {
			return image, originalErr
		}
		if len(media.Embedded) > 0 {
			if image, err := decode(ctx, media.Embedded, pixelLimit); err == nil {
				image.Preview = true
				return image, originalErr
			}
		}
	}
	return inbox.ViewerImage{}, originalErr
}

// DownloadOriginalPhoto retrieves an authenticated original without falling back to a thumbnail.
func DownloadOriginalPhoto(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey) ([]byte, error) {
	descriptor, outgoing, sender, err := s.ImageDescriptor(ctx, key)
	var photo waE2E.ImageMessage
	originalErr := ErrNoPhoto
	if err == nil && len(descriptor) > 0 && proto.Unmarshal(descriptor, &photo) == nil {
		if photo.GetViewOnce() {
			return nil, ErrNoPhoto
		}
		if c != nil {
			var data []byte
			data, originalErr = downloadOriginalPhoto(ctx, c, key, &photo, outgoing, sender)
			if originalErr == nil {
				return data, nil
			}
		}
	}
	if err == nil && c != nil && c.IsLoggedIn() && c.IsConnected() &&
		(errors.Is(originalErr, ErrNoPhoto) || photoSourceMissing(originalErr)) {
		if recovered := recoverPhotoMessage(ctx, c, key, outgoing, sender); recovered != nil && !recovered.GetViewOnce() {
			return downloadOriginalPhoto(ctx, c, key, recovered, outgoing, sender)
		}
	}
	return nil, originalErr
}

// ErrPhotoLegacySource indicates that the original needs the legacy in-memory
// authentication path, for example when history did not include a CDN hash.
var ErrPhotoLegacySource = errors.New("photo lacks a complete file descriptor")

// DownloadPhotoToFile authenticates the original in chunks.
func DownloadPhotoToFile(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, file whatsmeow.File) error {
	raw, outgoing, sender, err := s.ImageDescriptor(ctx, key)
	var photo waE2E.ImageMessage
	if err != nil || len(raw) == 0 || proto.Unmarshal(raw, &photo) != nil {
		return ErrPhotoLegacySource
	}
	if photo.GetViewOnce() {
		return ErrNoPhoto
	}
	if len(photo.GetFileSHA256()) != 32 || len(photo.GetFileEncSHA256()) != 32 || len(photo.GetMediaKey()) != 32 {
		return ErrPhotoLegacySource
	}
	ctx = context.WithValue(ctx, mediaBudgetKey{}, fullPhotoMax)
	err = downloadVerifiedFile(ctx, c, &photo, file)
	if photoSourceMissing(err) && c.IsLoggedIn() && c.IsConnected() {
		if path := renewedMediaPath(ctx, c, key, photo.GetMediaKey(), outgoing, sender); path != "" {
			photo.DirectPath = &path
			photo.URL = nil
			err = downloadVerifiedFile(ctx, c, &photo, file)
		}
		if photoSourceMissing(err) {
			return ErrPhotoLegacySource
		}
	}
	if errors.Is(err, errMediaBudget) {
		return ErrPhotoTooLarge
	}
	return err
}

func downloadVerifiedFile(ctx context.Context, c *whatsmeow.Client, media interface {
	whatsmeow.DownloadableMessage
	GetURL() string
}, file whatsmeow.File) error {
	if !trustedMediaURL(media.GetURL()) {
		return c.DownloadToFile(ctx, media, file)
	}
	err := c.DangerousInternals().DownloadAndDecryptToFile(ctx, media.GetURL(), media.GetMediaKey(),
		whatsmeow.GetMediaType(media), media.GetFileEncSHA256(), media.GetFileSHA256(), file)
	if err == nil || ctx.Err() != nil || errors.Is(err, errMediaBudget) || media.GetDirectPath() == "" {
		return err
	}
	if resetErr := file.Truncate(0); resetErr != nil {
		return errors.Join(err, resetErr)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return c.DownloadToFile(ctx, media, file)
}

func photoSourceMissing(err error) bool {
	return errors.Is(err, whatsmeow.ErrNoURLPresent) || errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith403) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) || errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410)
}

func recoverPhotoMessage(ctx context.Context, c *whatsmeow.Client, key inbox.MediaKey, outgoing bool, sender string) *waE2E.ImageMessage {
	return recoverMediaMessage(ctx, c, key, outgoing, sender).GetImageMessage()
}

func recoverMediaMessage(ctx context.Context, c *whatsmeow.Client, key inbox.MediaKey, outgoing bool, sender string) *waE2E.Message {
	chat, err := types.ParseJID(key.JID)
	if err != nil || !supported(chat) || ctx.Err() != nil {
		return nil
	}
	author := types.EmptyJID
	if !outgoing {
		author = chat
		if chat.Server == types.GroupServer {
			author, err = types.ParseJID(sender)
			if err != nil || !supported(author) {
				return nil
			}
		}
	}
	work, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	reply := make(chan *events.Message, 1)
	handler := c.AddEventHandler(func(raw any) {
		event, ok := raw.(*events.Message)
		if !ok || event.Info.ID != key.ID || event.UnavailableRequestID == "" || event.IsViewOnce || event.IsEphemeral {
			return
		}
		select {
		case reply <- event:
		default:
		}
	})
	defer c.RemoveEventHandler(handler)
	request, err := c.SendPeerMessage(work, c.BuildUnavailableMessageRequest(chat, author, key.ID))
	if err != nil {
		return nil
	}
	for {
		select {
		case event := <-reply:
			if event.UnavailableRequestID == request.ID {
				return event.Message
			}
		case <-work.Done():
			return nil
		}
	}
}

func downloadOriginalPhoto(ctx context.Context, c *whatsmeow.Client, key inbox.MediaKey, photo *waE2E.ImageMessage, outgoing bool, sender string) ([]byte, error) {
	// A download can exceed the length declared in the message after re-upload.
	// Enforce the console cap on the actual response and verify WhatsApp's hashes.
	ctx = context.WithValue(ctx, mediaBudgetKey{}, fullPhotoMax)
	data, err := downloadMediaSource(ctx, c, photo)
	if c.IsConnected() && c.IsLoggedIn() && photoSourceMissing(err) {
		if path := renewedMediaPath(ctx, c, key, photo.GetMediaKey(), outgoing, sender); path != "" {
			photo.DirectPath = &path
			data, err = downloadMediaPath(ctx, c, photo)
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
		case errors.Is(err, errMediaBudget):
			fmt.Println("Original photo exceeds the download budget")
			return nil, ErrPhotoTooLarge
		default:
			fmt.Printf("Original photo download failed: %T\n", err)
		}
		return nil, err
	}
	if len(data) > fullPhotoMax {
		clear(data)
		return nil, ErrPhotoTooLarge
	}
	return data, nil
}

// downloadMediaSource tries the signed URL exactly as received. The path
// lookup is useful for messages without a URL and as a fallback for stale URLs.
func downloadMediaSource(ctx context.Context, c *whatsmeow.Client, media interface {
	whatsmeow.DownloadableMessage
	GetURL() string
}) ([]byte, error) {
	if trustedMediaURL(media.GetURL()) && len(media.GetFileSHA256()) == 32 {
		work, cancel := context.WithTimeout(ctx, 20*time.Second)
		data, err := downloadSignedMedia(work, c, media)
		cancel()
		if err == nil {
			return data, nil
		}
		if media.GetDirectPath() == "" || ctx.Err() != nil || errors.Is(err, errMediaBudget) {
			return nil, err
		}
		data, pathErr := downloadMediaPath(ctx, c, media)
		if pathErr != nil {
			return nil, errors.Join(err, pathErr)
		}
		return data, nil
	}
	return downloadMediaPath(ctx, c, media)
}

func trustedMediaURL(raw string) bool {
	location, err := url.Parse(raw)
	if err != nil || location.Scheme != "https" || location.User != nil ||
		(location.Port() != "" && location.Port() != "443") || location.Path == "" {
		return false
	}
	host := strings.ToLower(location.Hostname())
	return strings.HasSuffix(host, ".whatsapp.net") || strings.HasSuffix(host, ".fbcdn.net")
}

func downloadSignedMedia(ctx context.Context, c *whatsmeow.Client, media interface {
	whatsmeow.DownloadableMessage
	GetURL() string
}) ([]byte, error) {
	key, encryptedHash, fileHash := media.GetMediaKey(), media.GetFileEncSHA256(), media.GetFileSHA256()
	if len(encryptedHash) == 32 {
		return c.DangerousInternals().DownloadAndDecrypt(ctx, media.GetURL(), key,
			whatsmeow.GetMediaType(media), encryptedHash, fileHash)
	}
	data, err := c.DangerousInternals().DownloadMedia(ctx, media.GetURL())
	if err != nil {
		return nil, err
	}
	if len(fileHash) == 32 && sha256.Sum256(data) == *(*[32]byte)(fileHash) {
		return data, nil
	}
	fail := func(err error) ([]byte, error) {
		clear(data)
		return nil, err
	}
	// Some history copies omit the encrypted checksum. The media HMAC
	// authenticates the ciphertext and the saved hash verifies the plaintext.
	const tagSize = 10
	if len(key) != 32 || len(fileHash) != 32 || len(data) <= tagSize || (len(data)-tagSize)%aes.BlockSize != 0 {
		return fail(whatsmeow.ErrInvalidMediaEncSHA256)
	}
	keys, err := hkdf.Key(sha256.New, key, nil, string(whatsmeow.GetMediaType(media)), 80)
	if err != nil {
		return fail(err)
	}
	defer clear(keys)
	iv := keys[:16]
	body, tag := data[:len(data)-tagSize], data[len(data)-tagSize:]
	mac := hmac.New(sha256.New, keys[48:80])
	mac.Write(iv)
	mac.Write(body)
	if !hmac.Equal(tag, mac.Sum(nil)[:tagSize]) {
		return fail(whatsmeow.ErrInvalidMediaHMAC)
	}
	block, err := aes.NewCipher(keys[16:48])
	if err != nil {
		return fail(err)
	}
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(body, body)
	padding := int(body[len(body)-1])
	if padding < 1 || padding > aes.BlockSize || padding > len(body) {
		return fail(whatsmeow.ErrInvalidMediaSHA256)
	}
	for _, value := range body[len(body)-padding:] {
		if int(value) != padding {
			return fail(whatsmeow.ErrInvalidMediaSHA256)
		}
	}
	body = body[:len(body)-padding]
	if sha256.Sum256(body) != *(*[32]byte)(fileHash) {
		return fail(whatsmeow.ErrInvalidMediaSHA256)
	}
	clear(data[len(body):])
	return body, nil
}

func downloadMediaPath(ctx context.Context, c *whatsmeow.Client, media whatsmeow.DownloadableMessage) ([]byte, error) {
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.Download(work, media)
}

// Group retries need the original participant as well as the chat.
func renewedMediaPath(parent context.Context, c *whatsmeow.Client, key inbox.MediaKey, mediaKey []byte, outgoing bool, sender string) string {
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
	ctx, stop := context.WithTimeout(parent, 12*time.Second)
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
