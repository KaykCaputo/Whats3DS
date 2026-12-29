//go:build !wasip1 && cgo

package whatsapp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"whats3ds/internal/inbox"
)

// The CDN stalls after opening a response and sends small chunks when resumed.
type stalledMedia struct {
	ctx    context.Context
	opened chan struct{}
	resume <-chan struct{}
	reader *bytes.Reader
}

func (b *stalledMedia) Read(p []byte) (int, error) {
	if b.opened != nil {
		close(b.opened)
		b.opened = nil
		select {
		case <-b.resume:
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		}
	}
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	return b.reader.Read(p[:min(len(p), 1139)])
}

func (b *stalledMedia) Close() error { return nil }

func TestStressInboxDuringPhotoDownload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER);
CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT);
CREATE TABLE whatsmeow_contacts(our_jid TEXT,their_jid TEXT,full_name TEXT,first_name TEXT,push_name TEXT,business_name TEXT);`)
	if err != nil {
		t.Fatal(err)
	}
	account := types.NewJID("123", types.DefaultUserServer)
	s := inbox.Store{DB: db, Account: account.String()}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	chat := types.NewJID("456", types.DefaultUserServer)
	key := inbox.MediaKey{JID: chat.String(), ID: "photo"}
	original := bytes.Repeat([]byte("photo sample"), 120000)
	secret := bytes.Repeat([]byte{42}, 32)
	encrypted := encryptTestMedia(t, original, secret, whatsmeow.MediaImage)
	plainHash, encHash := sha256.Sum256(original), sha256.Sum256(encrypted)
	voice := append([]byte("OggS"), bytes.Repeat([]byte{7}, 32<<10)...)
	encryptedVoice := encryptTestMedia(t, voice, secret, whatsmeow.MediaAudio)
	voiceHash, encryptedVoiceHash := sha256.Sum256(voice), sha256.Sum256(encryptedVoice)
	opened, resume := make(chan struct{}), make(chan struct{})
	httpClient := &http.Client{Transport: MediaBudgetTransport{Base: photoTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/voice.enc" {
			return &http.Response{StatusCode: http.StatusOK, ContentLength: int64(len(encryptedVoice)),
				Body: io.NopCloser(bytes.NewReader(encryptedVoice))}, nil
		}
		return &http.Response{StatusCode: 200, ContentLength: int64(len(encrypted)),
			Body: &stalledMedia{ctx: req.Context(), opened: opened, resume: resume, reader: bytes.NewReader(encrypted)}}, nil
	})}}
	client := NewClient(&store.Device{ID: &account}, httpClient)
	AttachInbox(ctx, client, db, &OncePhotos{}, func(err error) { t.Error(err) }, nil)
	dispatch := client.DangerousInternals().DispatchEvent
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	source := types.MessageSource{Chat: chat, Sender: chat}
	deliver := func(id string, stamp time.Time, message *waE2E.Message) {
		t.Helper()
		if dispatch(&events.Message{Info: types.MessageInfo{ID: id, Timestamp: stamp, MessageSource: source}, Message: message}) {
			t.Fatalf("message %s was rejected", id)
		}
	}
	deliver(key.ID, base, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		URL: new("https://media.example.whatsapp.net/photo.enc?signature=1"), FileLength: new(uint64(len(original))),
		MediaKey: secret, FileSHA256: plainHash[:], FileEncSHA256: encHash[:],
	}})
	file, err := os.CreateTemp(t.TempDir(), "photo")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	download := make(chan error, 1)
	go func() { download <- DownloadPhotoToFile(ctx, client, s, key, file) }()
	select {
	case <-opened:
	case err := <-download:
		t.Fatalf("download exited before opening the CDN response: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for batch := range 96 {
		thread := types.NewJID(fmt.Sprint(1000+batch%24), types.DefaultUserServer)
		jid := thread.String()
		conv := &waHistorySync.Conversation{ID: &jid, LastMsgTimestamp: new(uint64(base.Unix())), UnreadCount: new(uint32(0))}
		for row := range 4 {
			id := fmt.Sprintf("history-%d-%d", batch, row)
			conv.Messages = append(conv.Messages, &waHistorySync.HistorySyncMsg{Message: &waWeb.WebMessageInfo{
				Key:              &waCommon.MessageKey{RemoteJID: &jid, ID: &id, FromMe: new(false)},
				MessageTimestamp: new(uint64(base.Add(-time.Duration(batch+1) * time.Second).Unix())),
				Message:          &waE2E.Message{Conversation: new("Earlier message")},
			}})
		}
		history := &events.HistorySync{Data: &waHistorySync.HistorySync{Conversations: []*waHistorySync.Conversation{conv}}}
		if dispatch(history) || dispatch(history) {
			t.Fatalf("history batch %d failed", batch)
		}
		deliver(fmt.Sprintf("live-%d", batch), base.Add(time.Duration(batch+1)*time.Second), &waE2E.Message{Conversation: new("Olá 👋")})
		if _, err := s.Chats(ctx, batch%4, 0, ""); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("ação 👋 ", 1000)
	deliver("long", base.Add(2*time.Minute), &waE2E.Message{Conversation: &long})
	deliver("voice", base, &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
		URL: new("https://media.example.whatsapp.net/voice.enc?signature=2"), FileLength: new(uint64(len(voice))),
		MediaKey: secret, FileSHA256: voiceHash[:], FileEncSHA256: encryptedVoiceHash[:], Seconds: new(uint32(5)),
	}})
	gotVoice, err := DownloadVoice(ctx, client, s, inbox.MediaKey{JID: chat.String(), ID: "voice"})
	if err != nil || !bytes.Equal(gotVoice, voice) {
		t.Fatalf("voice unavailable during the stalled photo: %v", err)
	}
	pinned := types.NewJID("1000", types.DefaultUserServer).String()
	if err := s.SaveHistoryPin(ctx, db, pinned, uint32(base.Unix())); err != nil {
		t.Fatal(err)
	}
	if err := s.Name(ctx, db, pinned, "Saved contact", 4); err != nil {
		t.Fatal(err)
	}
	photo, err := os.ReadFile("testdata/original-photo.png")
	if err != nil {
		t.Fatal(err)
	}
	avatar, err := inbox.Thumbnail(photo)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetAvatar(ctx, pinned, avatar, base.Unix()); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(ctx, chat.String()); err != nil {
		t.Fatal(err)
	}
	// A replay must not revive messages that were deleted on another device.
	deleted := "live-0"
	if dispatch(&events.DeleteForMe{ChatJID: chat, MessageID: deleted, Timestamp: base.Add(3 * time.Minute)}) {
		t.Fatal("remote deletion failed")
	}
	deliver(deleted, base.Add(time.Second), &waE2E.Message{Conversation: new("Repeated live message")})
	expired := inbox.Message{JID: pinned, ID: "expired", Body: "Expired", Stamp: inbox.HistoryCutoff(time.Now()) - 1}
	if err := s.Save(ctx, db, expired, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExpireMessages(ctx, inbox.HistoryCutoff(time.Now())); err != nil {
		t.Fatal(err)
	}
	close(resume)
	select {
	case err := <-download:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	digest := sha256.New()
	if n, err := io.Copy(digest, file); err != nil || n != int64(len(original)) || !bytes.Equal(digest.Sum(nil), plainHash[:]) {
		t.Fatalf("photo after interleaved sync: %d bytes, err %v", n, err)
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM ui_messages").Scan(&count); err != nil || count != 482 {
		t.Fatalf("stored %d messages, want 482 after replay and pruning: %v", count, err)
	}
	page, err := s.Messages(ctx, chat.String(), 0)
	if err != nil || len(page) == 0 || page[0].ID != "long" {
		t.Fatalf("latest message missing: %v", err)
	}
	var rebuilt strings.Builder
	for part := 0; rebuilt.Len() < len(long); part++ {
		text, err := s.MessageText(ctx, page[0], part)
		if err != nil || text == "" {
			t.Fatalf("message window %d unavailable: %v", part, err)
		}
		rebuilt.WriteString(text)
	}
	if rebuilt.String() != long {
		t.Fatal("long UTF-8 message changed during replay")
	}
	chats, err := s.Chats(ctx, 0, 0, "")
	if err != nil || len(chats) < 2 || chats[0].JID != pinned || chats[0].Name != "Saved contact" ||
		chats[1].JID != chat.String() || chats[1].Unread != 0 {
		t.Fatalf("pin order, saved name or unread state lost after sync: %v", err)
	}
	got, _, err := s.Avatar(ctx, pinned)
	if err != nil || !bytes.Equal(got, avatar) {
		t.Fatalf("stored avatar changed during sync: %v", err)
	}
}

func TestStressPhotoPreviewsUseBoundedDiskPath(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER)"); err != nil {
		t.Fatal(err)
	}
	s := inbox.Store{DB: db, Account: "123@s.whatsapp.net"}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}

	pixels := make([]byte, inbox.PreviewBytes)
	const chat = "456@s.whatsapp.net"
	for i := range 48 {
		key := inbox.MediaKey{JID: chat, ID: fmt.Sprint(i)}
		const descriptor = "\x01"
		if err := s.SaveMedia(ctx, db, key, inbox.Media{Kind: 1, Descriptor: []byte(descriptor)}); err != nil {
			t.Fatal(err)
		}
		decoded := false
		err := RefreshDiskMedia(ctx, nil, s, key, pixels,
			func([]byte, []byte, int, bool) ([]byte, error) {
				t.Fatal("original photo was sent to the in-memory decoder")
				return nil, nil
			}, func(context.Context) error {
				decoded = true
				clear(pixels)
				pixels[0], pixels[3] = byte(i), 255
				return nil
			})
		if !decoded || err != nil {
			t.Fatalf("disk preview %d was not decoded: %v", i, err)
		}
		saved, err := s.CachedPreview(ctx, key)
		if err != nil || !bytes.Equal(saved, pixels) {
			t.Fatalf("disk preview %d wasn't cached: %v", i, err)
		}
	}
}
