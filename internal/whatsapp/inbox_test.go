//go:build !wasip1 && cgo

package whatsapp

import (
	"database/sql"
	"encoding/base64"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"whats3ds/internal/inbox"
)

func TestInboxRespectsRemoteReadState(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER)"); err != nil {
		t.Fatal(err)
	}
	account := types.NewJID("123", types.DefaultUserServer)
	chat := types.NewJID("456", types.DefaultUserServer)
	s := inbox.Store{DB: db, Account: account.String()}
	if err := s.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	client := NewClient(&store.Device{ID: &account}, nil)
	AttachInbox(t.Context(), client, db, &OncePhotos{}, func(err error) { t.Error(err) })
	dispatch := client.DangerousInternals().DispatchEvent
	assertUnread := func(want int) {
		t.Helper()
		var got int
		err := db.QueryRow("SELECT unread FROM ui_chats WHERE account=? AND jid=?", s.Account, chat.String()).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("unread = %d, want %d, err = %v", got, want, err)
		}
	}
	deliver := func(id string, stamp int64) {
		t.Helper()
		if dispatch(&events.Message{
			Info:    types.MessageInfo{ID: id, Timestamp: time.Unix(stamp, 0), MessageSource: types.MessageSource{Chat: chat}},
			Message: &waE2E.Message{Conversation: new("Hi")},
		}) {
			t.Fatal("message was not saved")
		}
	}
	history := &events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_RECENT.Enum(),
		Conversations: []*waHistorySync.Conversation{{
			ID: new(chat.String()), LastMsgTimestamp: new(uint64(100)), UnreadCount: new(uint32(2)),
		}},
	}}
	dispatch(history)
	assertUnread(2)
	deliver("newer", 120)
	assertUnread(3)
	dispatch(&events.MarkChatAsRead{
		JID: chat,
		Action: &waSyncAction.MarkChatAsReadAction{
			Read: new(true), MessageRange: &waSyncAction.SyncActionMessageRange{LastMessageTimestamp: new(int64(100))},
		},
	})
	assertUnread(1)
	dispatch(history)
	assertUnread(1)
	dispatch(&events.Receipt{
		MessageSource: types.MessageSource{Chat: chat, IsFromMe: true},
		Type:          types.ReceiptTypeReadSelf, MessageIDs: []types.MessageID{"newer"},
	})
	deliver("delayed", 119)
	assertUnread(0)
	deliver("after-read", 121)
	assertUnread(1)
}

func TestInboxCommitsBeforeAcknowledgingAndRetainsStickerDescriptor(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	account := types.NewJID("123", types.DefaultUserServer)
	chat := types.NewJID("456", types.DefaultUserServer)
	client := NewClient(&store.Device{ID: &account}, nil)
	var storageErr error
	handler := AttachInbox(t.Context(), client, db, &OncePhotos{}, func(err error) { storageErr = err })
	defer client.RemoveEventHandler(handler)
	event := &events.Message{
		Info: types.MessageInfo{ID: "sticker", MessageSource: types.MessageSource{Chat: chat}},
		Message: &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
			DirectPath: new("/sticker"), FileLength: new(uint64(42000)),
			PngThumbnail: make([]byte, 20<<10), IsAnimated: new(true),
		}},
	}
	dispatch := client.DangerousInternals().DispatchEvent
	if !dispatch(event) || storageErr == nil {
		t.Fatal("acknowledged a failed inbox write")
	}
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER)"); err != nil {
		t.Fatal(err)
	}
	s := inbox.Store{DB: db, Account: account.String()}
	if err := s.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	if dispatch(event) || dispatch(event) {
		t.Fatal("failed to commit event or its replay")
	}
	m, err := s.Media(t.Context(), inbox.MediaKey{JID: chat.String(), ID: event.Info.ID})
	if err != nil {
		t.Fatal(err)
	}
	var desc waE2E.StickerMessage
	if err := proto.Unmarshal(m.Descriptor, &desc); err != nil {
		t.Fatal(err)
	}
	if desc.GetDirectPath() != "/sticker" || len(desc.GetPngThumbnail()) != 0 || len(m.Embedded) != 20<<10 {
		t.Fatal("sticker lost download metadata or duplicated its thumbnail")
	}
	var unread int
	if err := db.QueryRow("SELECT unread FROM ui_chats WHERE account=? AND jid=?", s.Account, chat.String()).Scan(&unread); err != nil || unread != 1 {
		t.Fatalf("replayed unread count = %d, err = %v", unread, err)
	}
}

func TestAnimatedStickerPreview(t *testing.T) {
	// Two 4x4 lossless frames, red then blue.
	data, err := base64.StdEncoding.DecodeString("UklGRoQAAABXRUJQVlA4WAoAAAACAAAAAwAAAwAAQU5JTQYAAAAAAAAAAABBTk1GKAAAAAAAAAAAAAMAAAMAAGQAAAJWUDhMDwAAAC8DwAAABxD9j/4HIqL/AQBBTk1GKAAAAAAAAAAAAAMAAAMAAGQAAABWUDhMDwAAAC8DwAAABxDR//4HIqL/AQA=")
	if err != nil {
		t.Fatal(err)
	}
	pixels, err := inbox.StickerPreview(data)
	if err != nil || len(pixels) != inbox.PreviewSide*inbox.PreviewSide*4 {
		t.Fatalf("preview: %v (%d bytes)", err, len(pixels))
	}
	if pixels[0] != 255 || pixels[2] != 0 || pixels[3] != 255 {
		t.Fatalf("first frame pixel = %v", pixels[:4])
	}
	if _, err := inbox.StickerPreview(data[:40]); err == nil {
		t.Fatal("accepted truncated animation")
	}
}
