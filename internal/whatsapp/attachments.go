package whatsapp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"whats3ds/internal/inbox"
)

const voiceMax = 512 << 10

// SendAttachment uploads the selected photo, audio, voice message, or sticker and saves the sent message.
func SendAttachment(ctx context.Context, c *whatsmeow.Client, s inbox.Store, jid, caption string, kind int, seconds uint32, data, thumbnail []byte) error {
	return sendAttachment(ctx, c, s, jid, caption, kind, seconds, data, thumbnail, nil)
}

// SendSticker reuploads an original and any audio referenced by its descriptor.
func SendSticker(ctx context.Context, c *whatsmeow.Client, s inbox.Store, jid string, data []byte, source *waE2E.StickerMessage) error {
	return sendAttachment(ctx, c, s, jid, "", 2, 0, data, nil, source.GetAudioMessage())
}

func sendAttachment(ctx context.Context, c *whatsmeow.Client, s inbox.Store, jid, caption string, kind int, seconds uint32, data, thumbnail []byte, sound *waE2E.AudioMessage) error {
	target, err := types.ParseJID(jid)
	if err != nil || !supported(target) || !c.IsLoggedIn() {
		return errors.New("cannot send attachment")
	}
	mediaType := whatsmeow.MediaImage
	var cfg image.Config
	if kind == SoundAttachment {
		seconds = SoundSeconds(data)
		if seconds == 0 {
			return errors.New("invalid 3DS Sound recording")
		}
		mediaType = whatsmeow.MediaAudio
	} else if kind == 3 {
		if len(data) > voiceMax {
			return errors.New("invalid voice recording")
		}
		return SendVoice(ctx, c, s, jid, seconds, bytes.NewReader(data), nil)
	} else {
		var format string
		cfg, format, err = image.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 ||
			(kind == 1 && (format != "jpeg" || len(data) > 768<<10)) ||
			(kind == 2 && (format != "webp" || cfg.Width > 512 || cfg.Height > 512 || len(data) > mediaMax)) {
			return errors.New("unsupported attachment")
		}
	}
	var stickerAudio *waE2E.AudioMessage
	if kind == 2 && sound != nil {
		var err error
		stickerAudio, err = uploadStickerAudio(ctx, c, sound)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrStickerAudioUnavailable, err)
		}
	}
	upload, err := c.Upload(ctx, data, mediaType)
	if err != nil {
		return fmt.Errorf("upload attachment: %w", err)
	}
	msg := &waE2E.Message{}
	switch kind {
	case SoundAttachment:
		msg.AudioMessage = &waE2E.AudioMessage{
			URL: &upload.URL, DirectPath: &upload.DirectPath, FileLength: &upload.FileLength,
			MediaKey: upload.MediaKey, FileSHA256: upload.FileSHA256, FileEncSHA256: upload.FileEncSHA256,
			Mimetype: new("audio/mp4"), PTT: new(false), Seconds: &seconds,
		}
	case 1:
		msg.ImageMessage = &waE2E.ImageMessage{
			URL: &upload.URL, DirectPath: &upload.DirectPath, FileLength: &upload.FileLength,
			MediaKey: upload.MediaKey, FileSHA256: upload.FileSHA256, FileEncSHA256: upload.FileEncSHA256,
			Mimetype: new("image/jpeg"), Caption: &caption, Width: new(uint32(cfg.Width)), Height: new(uint32(cfg.Height)),
		}
		if len(thumbnail) > 0 && len(thumbnail) <= embeddedMax {
			msg.ImageMessage.JPEGThumbnail = thumbnail
		}
	case 2:
		msg.StickerMessage = &waE2E.StickerMessage{
			URL: &upload.URL, DirectPath: &upload.DirectPath, FileLength: &upload.FileLength,
			MediaKey: upload.MediaKey, FileSHA256: upload.FileSHA256, FileEncSHA256: upload.FileEncSHA256,
			Mimetype: new("image/webp"), Width: new(uint32(cfg.Width)), Height: new(uint32(cfg.Height)),
			IsAnimated: new(IsAnimatedSticker(data)),
		}
		if stickerAudio != nil {
			msg.StickerMessage.Audio = &waE2E.StickerMessage_AudioMessage{AudioMessage: stickerAudio}
		}
	default:
		return errors.New("unknown attachment type")
	}
	err = sendAttachmentMessage(ctx, c, s, target, msg)
	if kind == 2 && (err == nil || errors.Is(err, ErrLocalAfterSend)) {
		_ = s.SaveStickerFile(ctx, upload.FileSHA256, data)
	}
	return err
}

var ErrStickerAudioUnavailable = errors.New("sticker audio unavailable")

func uploadStickerAudio(ctx context.Context, c *whatsmeow.Client, source *waE2E.AudioMessage) (*waE2E.AudioMessage, error) {
	work, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	work = context.WithValue(work, mediaBudgetKey{}, voiceMax)
	data, err := downloadMediaSource(work, c, source)
	if err != nil {
		return nil, err
	}
	defer clear(data)
	if len(data) == 0 || len(data) > voiceMax {
		return nil, errors.New("sticker audio exceeds download budget")
	}
	upload, err := c.Upload(work, data, whatsmeow.MediaAudio)
	if err != nil {
		return nil, err
	}
	return &waE2E.AudioMessage{
		URL: &upload.URL, DirectPath: &upload.DirectPath, FileLength: &upload.FileLength,
		MediaKey: upload.MediaKey, FileSHA256: upload.FileSHA256, FileEncSHA256: upload.FileEncSHA256,
		Mimetype: source.Mimetype, Seconds: source.Seconds, PTT: source.PTT,
		MediaKeyTimestamp: new(time.Now().Unix()),
	}, nil
}

// SendVoice streams a recording into the encrypted upload file when a spool is available.
func SendVoice(ctx context.Context, c *whatsmeow.Client, s inbox.Store, jid string, seconds uint32, recording io.Reader, spool io.ReadWriteSeeker) error {
	target, err := types.ParseJID(jid)
	if err != nil || !supported(target) || !c.IsLoggedIn() {
		return errors.New("cannot send attachment")
	}
	var header [4]byte
	if _, err := io.ReadFull(recording, header[:]); err != nil || string(header[:]) != "OggS" || seconds == 0 {
		return errors.New("invalid voice recording")
	}
	recording = io.MultiReader(bytes.NewReader(header[:]), recording)
	upload, err := c.UploadReader(ctx, recording, spool, whatsmeow.MediaAudio)
	if err != nil {
		return fmt.Errorf("upload voice: %w", err)
	}
	return sendAttachmentMessage(ctx, c, s, target, &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
		URL: &upload.URL, DirectPath: &upload.DirectPath, FileLength: &upload.FileLength,
		MediaKey: upload.MediaKey, FileSHA256: upload.FileSHA256, FileEncSHA256: upload.FileEncSHA256,
		Mimetype: new("audio/ogg; codecs=opus"), PTT: new(true), Seconds: &seconds,
	}})
}

func sendAttachmentMessage(ctx context.Context, c *whatsmeow.Client, s inbox.Store, target types.JID, msg *waE2E.Message) error {
	res, err := c.SendMessage(ctx, target, msg)
	if err != nil {
		return fmt.Errorf("send attachment: %w", err)
	}
	err = transaction(ctx, s.DB, func(tx *sql.Tx) error {
		return save(ctx, s, tx, c.Store, &events.Message{
			Info: types.MessageInfo{ID: res.ID, Timestamp: res.Timestamp,
				MessageSource: types.MessageSource{Chat: target, IsFromMe: true, IsGroup: target.Server == types.GroupServer},
				PushName:      "You"},
			Message: msg,
		}, false, nil)
	})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrLocalAfterSend, err)
	}
	return nil
}

// IsAnimatedSticker identifies animation chunks in a WebP container.
func IsAnimatedSticker(data []byte) bool {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return false
	}
	for offset := 12; offset+8 <= len(data); {
		size := int(data[offset+4]) | int(data[offset+5])<<8 | int(data[offset+6])<<16 | int(data[offset+7])<<24
		if size < 0 || offset+8+size > len(data) {
			return false
		}
		chunk := string(data[offset : offset+4])
		if chunk == "ANIM" || chunk == "ANMF" {
			return true
		}
		offset += 8 + size + size&1
	}
	return false
}

// DownloadVoice retrieves and authenticates an Ogg Opus attachment.
func DownloadVoice(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey) ([]byte, error) {
	media, err := s.Media(ctx, key)
	if err != nil {
		return nil, err
	}
	var audio waE2E.AudioMessage
	switch media.Kind {
	case 2:
		var sticker waE2E.StickerMessage
		if err := proto.Unmarshal(media.Descriptor, &sticker); err != nil {
			return nil, err
		}
		sound := sticker.GetAudioMessage()
		if sound == nil {
			return nil, errors.New("sticker has no audio")
		}
		proto.Merge(&audio, sound)
	case 3:
		if len(media.Descriptor) == 0 || proto.Unmarshal(media.Descriptor, &audio) != nil {
			return nil, errors.New("voice message unavailable")
		}
	default:
		return nil, errors.New("voice message unavailable")
	}
	work, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	work = context.WithValue(work, mediaBudgetKey{}, voiceMax)
	data, err := downloadMediaSource(work, c, &audio)
	if err != nil {
		return nil, err
	}
	if len(data) > voiceMax || !bytes.HasPrefix(data, []byte("OggS")) {
		clear(data)
		return nil, errors.New("unsupported voice message")
	}
	return data, nil
}

// FavoriteSticker reads one entry without loading the phone's entire catalog.
func FavoriteSticker(ctx context.Context, s inbox.Store, offset int) (*waE2E.StickerMessage, error) {
	return readSticker(s.DB.QueryRowContext(ctx, `SELECT descriptor FROM ui_favorite_stickers
WHERE account=? AND descriptor IS NOT NULL
ORDER BY (position=0 AND action_stamp>0) DESC,
 CASE WHEN position=0 THEN action_stamp ELSE 0 END DESC,
 (position=0),position,rowid LIMIT 1 OFFSET ?`, s.Account, offset))
}

func readSticker(row *sql.Row) (*waE2E.StickerMessage, error) {
	var raw []byte
	if err := row.Scan(&raw); err != nil {
		return nil, err
	}
	var st waE2E.StickerMessage
	if err := proto.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

const recentStickerLimit = 24

// Query stickers directly so a burst of text messages does not hide them.
const chatStickerRows = ` FROM ui_media p
JOIN ui_messages m ON (m.account,m.jid,m.id)=(p.account,p.jid,p.id)
WHERE p.account=?1 AND p.jid=?2 AND p.kind=2 AND p.descriptor IS NOT NULL`

const recentStickerRows = ` FROM ui_recent_stickers r WHERE r.account=?1`

func StickerCounts(ctx context.Context, s inbox.Store, chat string) (favorites, recent, conversation int, err error) {
	chat, err = inbox.Canonical(ctx, s.DB, chat)
	if err != nil {
		return
	}
	err = s.DB.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM ui_favorite_stickers WHERE account=?1 AND descriptor IS NOT NULL),
		min(24,(SELECT count(*)`+recentStickerRows+`)),
		min(24,(SELECT count(*)`+chatStickerRows+`))`, s.Account, chat).Scan(&favorites, &recent, &conversation)
	return
}

func RecentSticker(ctx context.Context, s inbox.Store, offset int) (*waE2E.StickerMessage, error) {
	return readSticker(s.DB.QueryRowContext(ctx, `SELECT r.descriptor`+recentStickerRows+
		` ORDER BY r.stamp DESC,r.hash LIMIT 1 OFFSET ?2`, s.Account, offset))
}

// RecentStickerHead detects replacements when the list already has 24 entries.
func RecentStickerHead(ctx context.Context, s inbox.Store) (hash [32]byte, stamp int64, err error) {
	var raw []byte
	err = s.DB.QueryRowContext(ctx, `SELECT r.hash,r.stamp`+recentStickerRows+
		` ORDER BY r.stamp DESC,r.hash LIMIT 1`, s.Account).Scan(&raw, &stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return hash, 0, nil
	}
	copy(hash[:], raw)
	return
}

// ConversationStickerKeys keeps one source per sticker, newest first. Bound
// descriptor reads even if the chat contains hundreds of identical stickers.
func ConversationStickerKeys(ctx context.Context, s inbox.Store, chat string) ([]inbox.MediaKey, error) {
	jid, err := inbox.Canonical(ctx, s.DB, chat)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT m.id,p.descriptor`+chatStickerRows+
		` ORDER BY m.stamp DESC,m.id DESC LIMIT ?3`, s.Account, jid, 4*recentStickerLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := make(map[[32]byte]bool)
	var keys []inbox.MediaKey
	for len(keys) < recentStickerLimit && rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var st waE2E.StickerMessage
		if proto.Unmarshal(raw, &st) != nil || !usableSticker(&st) {
			continue
		}
		hash := [32]byte(st.FileSHA256)
		if !seen[hash] {
			seen[hash] = true
			keys = append(keys, inbox.MediaKey{JID: jid, ID: id})
		}
	}
	return keys, rows.Err()
}

// FindStickerMessage finds a reusable source for a catalog sticker. Match the
// encoded hash first to avoid loading unrelated descriptors into memory.
func FindStickerMessage(ctx context.Context, s inbox.Store, hash []byte) (*waE2E.StickerMessage, inbox.MediaKey) {
	var key inbox.MediaKey
	if len(hash) != 32 {
		return nil, key
	}
	var raw []byte
	err := s.DB.QueryRowContext(ctx, `SELECT p.descriptor,p.jid,p.id FROM ui_media p
JOIN ui_messages m ON (m.account,m.jid,m.id)=(p.account,p.jid,p.id)
WHERE p.account=? AND p.kind=2 AND instr(p.descriptor,?)>0
ORDER BY m.stamp DESC,m.id DESC LIMIT 1`, s.Account, hash).Scan(&raw, &key.JID, &key.ID)
	var sticker waE2E.StickerMessage
	if err != nil || proto.Unmarshal(raw, &sticker) != nil || !bytes.Equal(sticker.GetFileSHA256(), hash) {
		return nil, inbox.MediaKey{}
	}
	return &sticker, key
}

func FindStickerAudio(ctx context.Context, s inbox.Store, hash []byte) *waE2E.StickerMessage {
	for _, table := range []string{"ui_favorite_stickers", "ui_recent_stickers"} {
		source, err := readSticker(s.DB.QueryRowContext(ctx, `SELECT descriptor FROM `+table+
			` WHERE account=? AND hash=? AND descriptor IS NOT NULL`, s.Account, hash))
		if err == nil && source.GetAudioMessage() != nil {
			return source
		}
	}
	source, _ := FindStickerMessage(ctx, s, hash)
	return source
}

// SaveFavoriteFromMessage adds the sticker to this device's catalog.
func SaveFavoriteFromMessage(ctx context.Context, s inbox.Store, key inbox.MediaKey) (*waE2E.StickerMessage, error) {
	sticker, err := ChatSticker(ctx, s, key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || !usableSticker(sticker) {
		return nil, err
	}
	if err := storeFavorite(ctx, s, s.DB, sticker, true, false, time.Now().UnixMilli()); err != nil {
		return nil, err
	}
	return sticker, nil
}

func importPhoneStickers(ctx context.Context, s inbox.Store, tx *sql.Tx, history *waHistorySync.HistorySync, favoriteOffset int) error {
	descriptor := func(f *waHistorySync.StickerMetadata) *waE2E.StickerMessage {
		return &waE2E.StickerMessage{
			FileSHA256: f.FileSHA256, URL: f.URL, DirectPath: f.DirectPath, FileEncSHA256: f.FileEncSHA256,
			MediaKey: f.MediaKey, Width: f.Width, Height: f.Height, FileLength: f.FileLength, IsLottie: f.IsLottie, Mimetype: f.Mimetype,
		}
	}
	for position, f := range history.GetFavoriteStickers() {
		if f != nil {
			if err := storeFavorite(ctx, s, tx, descriptor(f), true, true, int64(favoriteOffset+position+1)); err != nil {
				return err
			}
		}
	}
	for _, f := range history.GetRecentStickers() {
		if f == nil {
			continue
		}
		st := descriptor(f)
		if err := storeRecentSticker(ctx, s, tx, st, f.GetLastStickerSentTS()); err != nil {
			return err
		}
	}
	return nil
}

func stickerTimeMillis(stamp int64) int64 {
	if stamp > 0 && stamp < 100_000_000_000 {
		return stamp * 1000
	}
	return stamp
}

func storeRecentSticker(ctx context.Context, s inbox.Store, q inbox.Execer, sticker *waE2E.StickerMessage, stamp int64) error {
	if !usableSticker(sticker) || stamp <= 0 {
		return nil
	}
	stamp = stickerTimeMillis(stamp)
	raw, err := proto.Marshal(sticker)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO ui_recent_stickers(account,hash,descriptor,stamp) VALUES(?,?,?,?)
ON CONFLICT(account,hash) DO UPDATE SET descriptor=excluded.descriptor,stamp=excluded.stamp
WHERE excluded.stamp >= ui_recent_stickers.stamp`, s.Account, sticker.FileSHA256, raw, stamp)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `DELETE FROM ui_recent_stickers WHERE account=?1 AND hash IN
(SELECT hash FROM ui_recent_stickers WHERE account=?1 ORDER BY stamp DESC,hash LIMIT -1 OFFSET ?2)`, s.Account, recentStickerLimit)
	return err
}

func removeRecentSticker(ctx context.Context, s inbox.Store, q inbox.Execer, stamp int64) error {
	if stamp <= 0 {
		return nil
	}
	_, err := q.ExecContext(ctx, `DELETE FROM ui_recent_stickers WHERE account=? AND stamp=?`, s.Account, stickerTimeMillis(stamp))
	return err
}

func applyStickerFavorite(ctx context.Context, s inbox.Store, index string, action *waSyncAction.StickerAction, stamp int64) error {
	if action == nil {
		return nil
	}
	hash := stickerIndexHash(index)
	if len(hash) != 32 {
		hash = stickerIndexHash(action.GetImageHash())
	}
	sticker := &waE2E.StickerMessage{
		FileSHA256: hash, URL: action.URL, DirectPath: action.DirectPath, FileEncSHA256: action.FileEncSHA256,
		MediaKey: action.MediaKey, Width: action.Width, Height: action.Height, FileLength: action.FileLength,
		IsLottie: action.IsLottie, Mimetype: action.Mimetype,
	}
	return storeFavorite(ctx, s, s.DB, sticker, action.GetIsFavorite(), false, stickerTimeMillis(stamp))
}

func stickerIndexHash(value string) []byte {
	raw := strings.TrimRight(value, "=")
	hash, err := base64.RawStdEncoding.DecodeString(raw)
	if err != nil {
		hash, _ = base64.RawURLEncoding.DecodeString(raw)
	}
	return hash
}

func storeFavorite(ctx context.Context, s inbox.Store, q inbox.Execer, st *waE2E.StickerMessage, active, history bool, position int64) error {
	if len(st.FileSHA256) != 32 {
		return nil
	}
	if !active {
		_, err := q.ExecContext(ctx, `INSERT INTO ui_favorite_stickers(account,hash,descriptor,action_stamp) VALUES(?,?,NULL,?)
ON CONFLICT(account,hash) DO UPDATE SET descriptor=NULL,position=0,action_stamp=excluded.action_stamp
WHERE excluded.action_stamp>=ui_favorite_stickers.action_stamp`, s.Account, st.FileSHA256, position)
		return err
	}
	if !usableSticker(st) {
		return nil
	}
	raw, err := proto.Marshal(st)
	if err != nil {
		return err
	}
	if history {
		_, err = q.ExecContext(ctx, `INSERT INTO ui_favorite_stickers(account,hash,descriptor,position) VALUES(?,?,?,?)
ON CONFLICT(account,hash) DO UPDATE SET position=excluded.position,
 descriptor=CASE WHEN ui_favorite_stickers.action_stamp=0 THEN excluded.descriptor ELSE ui_favorite_stickers.descriptor END
WHERE ui_favorite_stickers.descriptor IS NOT NULL`, s.Account, st.FileSHA256, raw, position)
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO ui_favorite_stickers(account,hash,descriptor,action_stamp) VALUES(?,?,?,?)
ON CONFLICT(account,hash) DO UPDATE SET descriptor=excluded.descriptor,action_stamp=excluded.action_stamp
WHERE excluded.action_stamp>=ui_favorite_stickers.action_stamp`, s.Account, st.FileSHA256, raw, position)
	return err
}

func usableSticker(st *waE2E.StickerMessage) bool {
	return len(st.FileSHA256) == 32 && !st.GetIsLottie() && st.GetFileLength() <= mediaMax &&
		(len(st.MediaKey) == 32 || len(st.FileEncSHA256) == 0) &&
		(st.GetDirectPath() != "" || st.GetURL() != "") && proto.Size(st) <= descriptorMax
}

func DownloadSticker(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, sticker *waE2E.StickerMessage) ([]byte, error) {
	hash := sticker.GetFileSHA256()
	limit := mediaMax
	if budget, ok := ctx.Value(mediaBudgetKey{}).(int); ok {
		limit = min(limit, budget)
	}
	if cached, _ := s.StickerFile(ctx, hash, limit); len(cached) > 0 {
		return cached, nil
	}
	data, err := downloadSticker(ctx, c, s, key, sticker)
	if err == nil {
		_ = s.SaveStickerFile(ctx, hash, data)
	}
	return data, err
}

func downloadSticker(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, sticker *waE2E.StickerMessage) ([]byte, error) {
	if limit, ok := ctx.Value(mediaBudgetKey{}).(int); !ok || limit > mediaMax {
		ctx = context.WithValue(ctx, mediaBudgetKey{}, mediaMax)
	}
	canRenew := key.ID != "" && c.IsConnected() && c.IsLoggedIn()
	initial := ctx
	data, err := downloadStickerSources(initial, c, sticker)
	if err == nil || !canRenew || ctx.Err() != nil || !photoSourceMissing(err) {
		return data, err
	}
	var outgoing bool
	var sender string
	if lookupErr := s.DB.QueryRowContext(ctx, `SELECT outgoing,sender_jid FROM ui_messages
WHERE account=? AND jid=? AND id=?`, s.Account, key.JID, key.ID).Scan(&outgoing, &sender); lookupErr != nil {
		return nil, err
	}
	renew, stop := context.WithTimeout(ctx, 6*time.Second)
	path := renewedMediaPath(renew, c, key, sticker.GetMediaKey(), outgoing, sender)
	stop()
	if path == "" {
		fmt.Println("Sticker media renewal: no fresh path")
		return nil, err
	}
	fmt.Println("Sticker media renewal: fresh path received")
	fresh := proto.CloneOf(sticker)
	fresh.URL, fresh.DirectPath = nil, &path
	data, err = downloadStickerSources(ctx, c, fresh)
	if err == nil {
		if raw, marshalErr := proto.Marshal(fresh); marshalErr == nil {
			_, _ = s.DB.ExecContext(ctx, `UPDATE ui_media SET descriptor=? WHERE account=? AND jid=? AND id=? AND kind=2`,
				raw, s.Account, key.JID, key.ID)
		}
	}
	return data, err
}

func downloadStickerSources(ctx context.Context, c *whatsmeow.Client, sticker *waE2E.StickerMessage) ([]byte, error) {
	if len(sticker.GetFileSHA256()) != 32 {
		return nil, whatsmeow.ErrNoURLPresent
	}
	var signedErr error
	if trustedMediaURL(sticker.GetURL()) {
		data, err := downloadSignedMedia(ctx, c, sticker)
		if err == nil {
			return data, nil
		}
		clear(data)
		signedErr = err
		if ctx.Err() != nil || errors.Is(err, errMediaBudget) {
			return nil, err
		}
	}
	path := sticker.GetDirectPath()
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		if signedErr != nil {
			return nil, signedErr
		}
		return nil, whatsmeow.ErrNoURLPresent
	}

	// Some synced descriptors only have a signed path. Preserve its query
	// exactly. The same encrypted or plaintext hash checks apply to this URL.
	direct := proto.CloneOf(sticker)
	// WhatsApp Web routes stickers separately from photos on the CDN.
	// The media key derivation still uses WhatsApp Image Keys.
	var conn *whatsmeow.MediaConn
	var err error
	if c.IsConnected() {
		conn, err = c.DangerousInternals().RefreshMediaConn(ctx, false)
	}
	if err != nil {
		signedErr = errors.Join(signedErr, err)
	}
	if conn != nil {
		hosts := slices.Clone(conn.Hosts)
		// Prefer the media host family used by the web sticker picker.
		slices.SortStableFunc(hosts, func(a, b whatsmeow.MediaConnHost) int {
			aFNA, bFNA := strings.HasSuffix(a.Hostname, ".fna.whatsapp.net"), strings.HasSuffix(b.Hostname, ".fna.whatsapp.net")
			if aFNA == bFNA {
				return 0
			}
			if aFNA {
				return -1
			}
			return 1
		})
		for _, host := range hosts {
			raw := "https://" + host.Hostname + path
			location, err := url.Parse(raw)
			if err != nil || !trustedMediaURL(raw) || location.Fragment != "" {
				continue
			}
			params := location.Query()
			if params.Has("mms-type") && params.Get("mms-type") != "sticker" {
				continue // Keep signed query parameters intact.
			}
			fields := make([]string, 0, 3)
			if location.RawQuery != "" {
				fields = append(fields, location.RawQuery)
			}
			if !params.Has("hash") && len(sticker.GetFileEncSHA256()) == 32 {
				fields = append(fields, "hash="+base64.URLEncoding.EncodeToString(sticker.GetFileEncSHA256()))
			}
			if !params.Has("mms-type") {
				fields = append(fields, "mms-type=sticker&__wa-mms=")
			}
			location.RawQuery = strings.Join(fields, "&")
			direct.URL = new(location.String())
			if direct.GetURL() == sticker.GetURL() {
				continue
			}
			data, err := downloadSignedMedia(ctx, c, direct)
			if err == nil {
				return data, nil
			}
			clear(data)
			signedErr = errors.Join(signedErr, err)
			if errors.Is(err, errMediaBudget) {
				return nil, signedErr
			}
			if photoSourceMissing(err) {
				break
			}
			if ctx.Err() != nil {
				break
			}
		}
	}
	direct.URL = new("https://mmg.whatsapp.net" + path)
	if ctx.Err() == nil && trustedMediaURL(direct.GetURL()) && direct.GetURL() != sticker.GetURL() {
		data, err := downloadSignedMedia(ctx, c, direct)
		if err == nil {
			return data, nil
		}
		clear(data)
		signedErr = errors.Join(signedErr, err)
	}
	if signedErr == nil {
		signedErr = whatsmeow.ErrNoURLPresent
	}
	return nil, signedErr
}

func StickerDownloadStatus(err error) (label, detail string) {
	var response whatsmeow.DownloadHTTPError
	switch {
	case errors.Is(err, errMediaBudget):
		return "Sticker is too large", "size limit"
	case errors.Is(err, context.DeadlineExceeded):
		return "Download timed out", "timeout"
	case errors.Is(err, whatsmeow.ErrInvalidMediaSHA256),
		errors.Is(err, whatsmeow.ErrInvalidMediaEncSHA256), errors.Is(err, whatsmeow.ErrInvalidMediaHMAC):
		return "Sticker failed verification", "invalid media hash or MAC"
	case errors.As(err, &response) && response.Response != nil:
		code := response.Response.StatusCode
		if code == http.StatusForbidden || code == http.StatusNotFound || code == http.StatusGone {
			return "Sticker expired. Ask for a resend.", fmt.Sprintf("HTTP %d", code)
		}
		return "Download failed", fmt.Sprintf("HTTP %d", code)
	case errors.Is(err, whatsmeow.ErrNoURLPresent):
		return "Sticker has no download link", "missing source"
	default:
		return "Download failed", fmt.Sprintf("%T", err)
	}
}

// ChatSticker reads the descriptor for an on-screen message without loading its preview.
func ChatSticker(ctx context.Context, s inbox.Store, key inbox.MediaKey) (*waE2E.StickerMessage, error) {
	return readSticker(s.DB.QueryRowContext(ctx, `SELECT descriptor FROM ui_media
WHERE account=? AND jid=? AND id=? AND kind=2 AND descriptor IS NOT NULL`, s.Account, key.JID, key.ID))
}

func LoadStickerAnimation(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, frameLimit int, decode inbox.StickerFrameDecoder) ([]inbox.StickerFrame, error) {
	sticker, err := ChatSticker(ctx, s, key)
	if err != nil {
		return nil, err
	}
	data, err := DownloadSticker(ctx, c, s, key, sticker)
	if err != nil {
		return nil, err
	}
	defer clear(data)
	if !IsAnimatedSticker(data) {
		return nil, nil
	}
	return inbox.DecodeStickerAnimationWithDecoder(ctx, data, frameLimit, inbox.MaxPreviewSourceSide, decode)
}
