//go:build !wasip1 && cgo

package whatsapp

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"whats3ds/internal/inbox"
)

func TestDeletedChatDoesNotReturnWithHistory(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER); CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT)"); err != nil {
		t.Fatal(err)
	}
	account := types.NewJID("123", types.DefaultUserServer)
	chat := types.NewJID("456", types.DefaultUserServer)
	s := inbox.Store{DB: db, Account: account.String()}
	ctx := t.Context()
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	client := NewClient(&store.Device{ID: &account}, nil)
	AttachInbox(ctx, client, db, &OncePhotos{}, func(err error) { t.Error(err) })
	dispatch := client.DangerousInternals().DispatchEvent
	base := time.Now().Add(-time.Hour).Unix()
	deliver := func(id string, stamp int64) {
		t.Helper()
		if dispatch(&events.Message{
			Info:    types.MessageInfo{ID: id, Timestamp: time.Unix(base+stamp, 0), MessageSource: types.MessageSource{Chat: chat}},
			Message: &waE2E.Message{Conversation: new("Hi")},
		}) {
			t.Fatal("message event failed")
		}
	}
	deliver("old", 100)
	deliver("also-old", 101)
	if dispatch(&events.DeleteChat{
		JID: chat, Timestamp: time.Unix(base+200, 0),
		Action: &waSyncAction.DeleteChatAction{MessageRange: &waSyncAction.SyncActionMessageRange{LastMessageTimestamp: new(base + 101)}},
	}) {
		t.Fatal("delete event failed")
	}
	if dispatch(&events.HistorySync{Data: &waHistorySync.HistorySync{Conversations: []*waHistorySync.Conversation{{
		ID: new(chat.String()), LastMsgTimestamp: new(uint64(base + 101)),
		Messages: []*waHistorySync.HistorySyncMsg{{Message: &waWeb.WebMessageInfo{
			Key:     &waCommon.MessageKey{RemoteJID: new(chat.String()), ID: new("old"), FromMe: new(false)},
			Message: &waE2E.Message{Conversation: new("Hi")}, MessageTimestamp: new(uint64(base + 100)),
		}}},
	}}}}) {
		t.Fatal("history event failed")
	}
	for _, table := range []string{"ui_chats", "ui_messages"} {
		var count int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s still contains %d rows after deletion and replay, err = %v", table, count, err)
		}
	}
	deliver("new", 150)
	if dispatch(&events.DeleteForMe{ChatJID: chat, MessageID: "new", Timestamp: time.Unix(base+201, 0)}) {
		t.Fatal("message deletion failed")
	}
	deliver("new", 150)
	deliver("newer", 180)
	messages, err := s.Messages(ctx, chat.String(), 0)
	if err != nil || len(messages) != 1 || messages[0].ID != "newer" {
		t.Fatalf("unexpected messages after deletion: %+v, err = %v", messages, err)
	}
}

func TestDeletingMessagePreservesPinnedConversationOrder(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER);
CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT);
CREATE TABLE whatsmeow_contacts(our_jid TEXT,their_jid TEXT,full_name TEXT,first_name TEXT,push_name TEXT,business_name TEXT);`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	account := types.NewJID("123", types.DefaultUserServer)
	first := types.NewJID("456", types.DefaultUserServer).String()
	second := types.NewJID("789", types.DefaultUserServer).String()
	s := inbox.Store{DB: db, Account: account.String()}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	for _, chat := range []string{first, second} {
		if _, err := db.Exec(`INSERT INTO whatsmeow_chat_settings(our_jid,chat_jid,pinned) VALUES(?,?,1)`, account.String(), chat); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Now().Add(-time.Hour).Unix()
	for _, message := range []inbox.Message{
		{JID: first, ID: "latest", Body: "latest", Stamp: base + 300},
		{JID: second, ID: "second-latest", Body: "second", Stamp: base + 200},
	} {
		if err := s.Save(ctx, db, message, false); err != nil {
			t.Fatal(err)
		}
	}
	before, err := s.Chats(ctx, 0, 0, "")
	if err != nil || len(before) < 2 || before[0].JID != first {
		t.Fatalf("initial pinned order = %+v, err = %v", before, err)
	}
	if err := s.ApplyDeletion(ctx, db, first, "latest", base+301); err != nil {
		t.Fatal(err)
	}
	after, err := s.Chats(ctx, 0, 0, "")
	if err != nil || len(after) < 2 || after[0].JID != first {
		t.Fatalf("pinned order changed after deleting latest message: %+v, err = %v", after, err)
	}
}

func TestVisibleEmbeddedPreviewWorksOffline(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER)"); err != nil {
		t.Fatal(err)
	}
	s := inbox.Store{DB: db, Account: "123@s.whatsapp.net"}
	if err := s.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	key := inbox.MediaKey{JID: "456@s.whatsapp.net", ID: "photo"}
	img := image.NewNRGBA(image.Rect(0, 0, 8, 4))
	img.SetNRGBA(4, 2, color.NRGBA{R: 255, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveMedia(t.Context(), db, key, inbox.Media{Kind: 1, Embedded: encoded.Bytes()}); err != nil {
		t.Fatal(err)
	}
	pixels := bytes.Repeat([]byte{255}, inbox.PreviewBytes)
	if ready, err := RefreshEmbeddedPreview(t.Context(), s, key, pixels); !ready || err != nil {
		t.Fatalf("embedded preview ready = %t, err = %v", ready, err)
	}
	clear(pixels)
	preview, err := s.CachedPreview(t.Context(), key)
	if err != nil || len(preview) != inbox.PreviewBytes || preview[3] != 0 || bytes.Equal(pixels, preview) {
		t.Fatalf("invalid cached preview of %d bytes, err = %v", len(preview), err)
	}

	// Declining a large preview during history must leave it eligible for
	// the ordinary worker after the history notification completes.
	key.ID = "larger-sticker"
	descriptor, err := proto.Marshal(&waE2E.StickerMessage{FileLength: new(uint64((128 << 10) + 1))})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveMedia(t.Context(), db, key, inbox.Media{Kind: 2, Descriptor: descriptor}); err != nil {
		t.Fatal(err)
	}
	if err := RefreshCompactMedia(t.Context(), nil, s, key, pixels); err == nil {
		t.Fatal("the compact preview accepted an oversized source")
	}
	media, err := s.Media(t.Context(), key)
	if err != nil || media.Checked != 0 || len(media.Preview) != 0 {
		t.Fatalf("compact attempt changed the cache: checked=%d, bytes=%d, err=%v", media.Checked, len(media.Preview), err)
	}
}

func TestInboxRespectsRemoteReadState(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER); CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT)"); err != nil {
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
	base := time.Now().Add(-time.Hour).Unix()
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
			Info:    types.MessageInfo{ID: id, Timestamp: time.Unix(base+stamp, 0), MessageSource: types.MessageSource{Chat: chat}},
			Message: &waE2E.Message{Conversation: new("Hi")},
		}) {
			t.Fatal("message was not saved")
		}
	}
	history := &events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_RECENT.Enum(),
		Conversations: []*waHistorySync.Conversation{{
			ID: new(chat.String()), LastMsgTimestamp: new(uint64(base + 100)), UnreadCount: new(uint32(2)),
		}},
	}}
	dispatch(history)
	assertUnread(2)
	deliver("newer", 120)
	assertUnread(3)
	dispatch(&events.MarkChatAsRead{
		JID: chat,
		Action: &waSyncAction.MarkChatAsReadAction{
			Read: new(true), MessageRange: &waSyncAction.SyncActionMessageRange{LastMessageTimestamp: new(base + 100)},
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

func TestInboxLoadsWholeMessageInBoundedWindows(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER)"); err != nil {
		t.Fatal(err)
	}
	s := inbox.Store{DB: db, Account: "123@s.whatsapp.net"}
	if err := s.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("olá 👋\n", 600) + "Fim."
	message := inbox.Message{JID: "456@s.whatsapp.net", ID: "long", Body: body, Stamp: 1}
	if err := s.Save(t.Context(), db, message, true); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages(t.Context(), message.JID, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("Messages returned %d rows, err = %v", len(msgs), err)
	}
	var rebuilt strings.Builder
	for part := 0; part*inbox.ViewBodyRunes < msgs[0].BodyRunes; part++ {
		chunk, err := s.MessageText(t.Context(), msgs[0], part)
		if err != nil || len(chunk) >= inbox.ViewBodyBytes {
			t.Fatalf("part %d has %d bytes, err = %v", part, len(chunk), err)
		}
		rebuilt.WriteString(chunk)
	}
	if rebuilt.String() != body {
		t.Fatalf("rebuilt %d of %d bytes", rebuilt.Len(), len(body))
	}
	// A duplicate from history repairs a message stored by the previous version.
	if _, err := db.Exec("UPDATE ui_messages SET body=? WHERE id=?", inbox.Limit(body, 4096), message.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(t.Context(), db, message, false); err != nil {
		t.Fatal(err)
	}
	var restored string
	if err := db.QueryRow("SELECT body FROM ui_messages WHERE id=?", message.ID).Scan(&restored); err != nil || restored != body {
		t.Fatalf("history restored %d of %d bytes, err = %v", len(restored), len(body), err)
	}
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
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER); CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT)"); err != nil {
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

func TestHistoryRetentionPreservesPinnedOrderAndRecentMessages(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER);
CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT);
CREATE TABLE whatsmeow_contacts(our_jid TEXT,their_jid TEXT,full_name TEXT,first_name TEXT,push_name TEXT,business_name TEXT);`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	account := types.NewJID("123", types.DefaultUserServer)
	s := inbox.Store{DB: db, Account: account.String()}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	pinned, olderPin, recent := "456@s.whatsapp.net", "654@s.whatsapp.net", "789@s.whatsapp.net"
	cutoff := inbox.HistoryCutoff(time.Now())
	for _, msg := range []inbox.Message{
		{JID: pinned, ID: "expired", Body: "Old photo", Stamp: cutoff - 1},
		{JID: olderPin, ID: "older-pin", Body: "Older pin, newer message", Stamp: cutoff + 120},
		{JID: recent, ID: "latest", Body: "Most recent", Stamp: cutoff + 180},
	} {
		if err := s.Save(ctx, db, msg, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveMedia(ctx, db, inbox.MediaKey{JID: pinned, ID: "expired"}, inbox.Media{Kind: 1, Embedded: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveReceipt(ctx, db, pinned, "expired", inbox.ReceiptRead); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveHistoryPin(ctx, db, olderPin, 100); err != nil {
		t.Fatal(err)
	}
	client := NewClient(&store.Device{ID: &account}, nil)
	AttachInbox(ctx, client, db, &OncePhotos{}, func(err error) { t.Error(err) })
	historyMessage := func(id string, stamp int64) *waHistorySync.HistorySyncMsg {
		return &waHistorySync.HistorySyncMsg{Message: &waWeb.WebMessageInfo{
			Key:     &waCommon.MessageKey{RemoteJID: new(pinned), ID: new(id), FromMe: new(false)},
			Message: &waE2E.Message{Conversation: new("From history")}, MessageTimestamp: new(uint64(stamp)),
		}}
	}
	if client.DangerousInternals().DispatchEvent(&events.HistorySync{Data: &waHistorySync.HistorySync{
		Conversations: []*waHistorySync.Conversation{{
			ID: new(pinned), Name: new("Pinned conversation"), Pinned: new(uint32(200)),
			Messages: []*waHistorySync.HistorySyncMsg{historyMessage("outside-window", cutoff-60), historyMessage("inside-window", cutoff+60)},
		}},
	}}) {
		t.Fatal("failed to import history")
	}
	if more, err := s.ExpireMessages(ctx, cutoff); err != nil || !more {
		t.Fatalf("expire batch = %t, %v", more, err)
	}
	if more, err := s.ExpireMessages(ctx, cutoff); err != nil || more {
		t.Fatalf("unexpected second batch = %t, %v", more, err)
	}
	msgs, err := s.Messages(ctx, pinned, 0)
	if err != nil || len(msgs) != 1 || msgs[0].ID != "inside-window" {
		t.Fatalf("retained messages = %+v, err = %v", msgs, err)
	}
	chats, err := s.Chats(ctx, 0, 0, "")
	if err != nil || len(chats) != 3 || chats[0].JID != pinned || chats[0].Name != "Pinned conversation" || chats[1].JID != olderPin || chats[2].JID != recent {
		t.Fatalf("ordered conversations = %+v, err = %v", chats, err)
	}
	for _, table := range []string{"ui_media", "ui_receipts"} {
		var count int
		if err := db.QueryRow(`SELECT count(*) FROM ` + table + ` WHERE id='expired'`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s retains %d expired rows, err = %v", table, count, err)
		}
	}
}

func TestInboxTransactionRetriesAfterRollingBack(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE messages (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	attempts := 0
	err = transaction(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO messages VALUES ('message')`); err != nil {
			return err
		}
		attempts++
		if attempts == 1 {
			return inbox.ErrStorageMemory
		}
		return nil
	})
	var count int
	if err != nil || attempts != 2 {
		t.Fatalf("transaction attempts = %d, err = %v", attempts, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM messages`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("saved messages = %d, err = %v", count, err)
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
