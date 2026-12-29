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
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER); CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT)"); err != nil {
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
	AttachInbox(ctx, client, db, &OncePhotos{}, func(err error) { t.Error(err) }, nil)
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
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER);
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
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER)"); err != nil {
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
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER); CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT)"); err != nil {
		t.Fatal(err)
	}
	account := types.NewJID("123", types.DefaultUserServer)
	chat := types.NewJID("456", types.DefaultUserServer)
	s := inbox.Store{DB: db, Account: account.String()}
	if err := s.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	client := NewClient(&store.Device{ID: &account}, nil)
	AttachInbox(t.Context(), client, db, &OncePhotos{}, func(err error) { t.Error(err) }, nil)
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
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER)"); err != nil {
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
	handler := AttachInbox(t.Context(), client, db, &OncePhotos{}, func(err error) { storageErr = err }, nil)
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
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER); CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT)"); err != nil {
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
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER);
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
	AttachInbox(ctx, client, db, &OncePhotos{}, func(err error) { t.Error(err) }, nil)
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

func TestStickerFavoriteRemovalSurvivesHistoryReplay(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER)`); err != nil {
		t.Fatal(err)
	}
	s := inbox.Store{DB: db, Account: "123@s.whatsapp.net"}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	hash := bytes.Repeat([]byte{250}, 32)
	sticker := &waE2E.StickerMessage{
		FileSHA256: hash, DirectPath: new("/sticker.enc"),
		MediaKey: bytes.Repeat([]byte{2}, 32),
	}
	if err := storeFavorite(ctx, s, db, sticker, true, true, 0); err != nil {
		t.Fatal(err)
	}
	found, err := FavoriteSticker(ctx, s, 0)
	if err != nil || !proto.Equal(found, sticker) {
		t.Fatalf("history favorite = %v, err = %v", found, err)
	}
	index := base64.RawURLEncoding.EncodeToString(hash)
	if err := applyStickerFavorite(ctx, s, index, &waSyncAction.StickerAction{IsFavorite: new(false)}, 0); err != nil {
		t.Fatal(err)
	}
	if err := storeFavorite(ctx, s, db, sticker, true, true, 0); err != nil {
		t.Fatal(err)
	}
	if found, err := FavoriteSticker(ctx, s, 0); err != sql.ErrNoRows {
		t.Fatalf("removed favorite reappeared: %v, err = %v", found, err)
	}
	if err := applyStickerFavorite(ctx, s, index, &waSyncAction.StickerAction{
		IsFavorite: new(true), DirectPath: sticker.DirectPath, MediaKey: sticker.MediaKey,
	}, 0); err != nil {
		t.Fatal(err)
	}
	if found, err := FavoriteSticker(ctx, s, 0); err != nil || !proto.Equal(found, sticker) {
		t.Fatalf("favorite added on phone = %v, err = %v", found, err)
	}
}

func TestFavoriteStickersKeepCatalogOrder(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER)`); err != nil {
		t.Fatal(err)
	}
	s := inbox.Store{DB: db, Account: "123@s.whatsapp.net"}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	first := &waE2E.StickerMessage{FileSHA256: bytes.Repeat([]byte{0xff}, 32), DirectPath: new("/first"), MediaKey: bytes.Repeat([]byte{1}, 32)}
	second := &waE2E.StickerMessage{FileSHA256: bytes.Repeat([]byte{0x01}, 32), DirectPath: new("/second"), MediaKey: bytes.Repeat([]byte{2}, 32)}
	for _, sticker := range []*waE2E.StickerMessage{first, second} {
		if err := storeFavorite(ctx, s, db, sticker, true, false, 0); err != nil {
			t.Fatal(err)
		}
	}
	for offset, want := range []*waE2E.StickerMessage{first, second} {
		got, err := FavoriteSticker(ctx, s, offset)
		if err != nil {
			t.Fatalf("favorite %d: %v", offset, err)
		}
		if !bytes.Equal(got.GetFileSHA256(), want.GetFileSHA256()) {
			t.Fatalf("favorite %d = %x, err = %v; want %x", offset, got.GetFileSHA256(), err, want.GetFileSHA256())
		}
	}
}

func TestStickerPickerCatalogFromLinkedHistory(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER);
CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT);`); err != nil {
		t.Fatal(err)
	}
	account := types.NewJID("123", types.DefaultUserServer)
	chat := types.NewJID("456", types.DefaultUserServer)
	s := inbox.Store{DB: db, Account: account.String()}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	client := NewClient(&store.Device{ID: &account}, nil)
	AttachInbox(ctx, client, db, &OncePhotos{}, func(err error) { t.Error(err) }, nil)
	dispatch := client.DangerousInternals().DispatchEvent
	meta := func(id byte, stamp int64) *waHistorySync.StickerMetadata {
		return &waHistorySync.StickerMetadata{FileSHA256: bytes.Repeat([]byte{id}, 32),
			MediaKey: bytes.Repeat([]byte{1}, 32), DirectPath: new("/sticker.enc"), LastStickerSentTS: &stamp}
	}
	favorite, recent, second, third := meta(1, 20), meta(2, 10), meta(3, 30), meta(4, 40)
	notification := &waE2E.HistorySyncNotification{}
	if failed := dispatch(&events.HistorySync{Notification: notification, Data: &waHistorySync.HistorySync{
		FavoriteStickers: []*waHistorySync.StickerMetadata{favorite, second},
		RecentStickers:   []*waHistorySync.StickerMetadata{favorite, recent},
	}}); failed {
		t.Fatal("sticker batch did not import")
	}
	if failed := dispatch(&events.HistorySync{Notification: notification, Data: &waHistorySync.HistorySync{
		FavoriteStickers: []*waHistorySync.StickerMetadata{third},
	}}); failed {
		t.Fatal("second sticker batch did not import")
	}
	for i, want := range []*waHistorySync.StickerMetadata{favorite, second, third} {
		got, err := FavoriteSticker(ctx, s, i)
		if err != nil || !bytes.Equal(got.GetFileSHA256(), want.GetFileSHA256()) {
			t.Fatalf("favorite %d lost its position between batches: %v", i, err)
		}
	}
	original := &waE2E.StickerMessage{FileSHA256: recent.FileSHA256, MediaKey: recent.MediaKey,
		DirectPath: new("/chat-sticker.enc")}
	if failed := dispatch(&events.Message{Info: types.MessageInfo{ID: "chat-sticker", Timestamp: time.Now(),
		MessageSource: types.MessageSource{Chat: chat, IsFromMe: true}}, Message: &waE2E.Message{StickerMessage: original}}); failed {
		t.Fatal("chat sticker did not import")
	}
	if _, err := db.ExecContext(ctx, `WITH RECURSIVE seq(n) AS
	(SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<100)
INSERT INTO ui_messages(account,jid,id,sender,body,stamp,outgoing)
SELECT ?,?,'text-' || n,'Test','Newer text',?+n,0 FROM seq`,
		s.Account, chat.String(), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	favorites, recents, fromChat, err := StickerCounts(ctx, s, chat.String())
	if err != nil || favorites != 3 || recents != 2 || fromChat != 1 {
		t.Fatalf("sticker catalog counts: %d favorites, %d recent, %d chat, err %v", favorites, recents, fromChat, err)
	}
	loaded, err := RecentSticker(ctx, s, 0)
	if err != nil || !bytes.Equal(loaded.GetFileSHA256(), recent.GetFileSHA256()) || loaded.GetDirectPath() != original.GetDirectPath() {
		t.Fatalf("newly sent sticker did not move to the front of recents: %v", err)
	}
	loaded, err = RecentSticker(ctx, s, 1)
	if err != nil || !bytes.Equal(loaded.GetFileSHA256(), favorite.GetFileSHA256()) {
		t.Fatalf("favorite missing from recents: %v", err)
	}
	keys, err := ConversationStickerKeys(ctx, s, chat.String())
	if err != nil || len(keys) != 1 || keys[0].ID != "chat-sticker" {
		t.Fatalf("chat stickers %v: %v", keys, err)
	}
	loaded, err = ChatSticker(ctx, s, keys[0])
	if err != nil || !proto.Equal(loaded, original) {
		t.Fatalf("could not reuse a sticker from the conversation: %v", err)
	}
	loaded, source := FindStickerMessage(ctx, s, recent.FileSHA256)
	if source.JID != chat.String() || source.ID != "chat-sticker" || !proto.Equal(loaded, original) {
		t.Fatalf("could not find the message for the catalog sticker: %+v", source)
	}
	if loaded, _ := FindStickerMessage(ctx, s, favorite.FileSHA256); loaded != nil {
		t.Fatal("matched a catalog sticker with no message copy")
	}
	sound := &waE2E.AudioMessage{DirectPath: new("/audio.enc"), Mimetype: new("audio/ogg; codecs=opus")}
	incoming := &waE2E.StickerMessage{FileSHA256: third.FileSHA256, MediaKey: third.MediaKey,
		DirectPath: new("/incoming.enc"), Audio: &waE2E.StickerMessage_AudioMessage{AudioMessage: sound}}
	if failed := dispatch(&events.Message{Info: types.MessageInfo{ID: "incoming-sticker", Timestamp: time.Now().Add(time.Second),
		MessageSource: types.MessageSource{Chat: chat}}, Message: &waE2E.Message{StickerMessage: incoming}}); failed {
		t.Fatal("received sticker did not import")
	}
	if failed := dispatch(&events.Message{Info: types.MessageInfo{ID: "repeat", Timestamp: time.Now().Add(-time.Hour), MessageSource: types.MessageSource{Chat: chat}}, Message: &waE2E.Message{StickerMessage: original}}); failed {
		t.Fatal("repeated sticker did not import")
	}
	keys, err = ConversationStickerKeys(ctx, s, chat.String())
	if err != nil || len(keys) != 2 || keys[0].ID != "incoming-sticker" || keys[1].ID != "chat-sticker" {
		t.Fatalf("chat stickers %v: %v", keys, err)
	}
	if hash, _, err := RecentStickerHead(ctx, s); err != nil || !bytes.Equal(hash[:], third.FileSHA256) {
		t.Fatalf("received sticker did not become most recent: %v", err)
	}
	if source := FindStickerAudio(ctx, s, third.FileSHA256); !proto.Equal(source.GetAudioMessage(), sound) {
		t.Fatal("could not recover the received sticker's audio using its file hash")
	}
	if _, err := SaveFavoriteFromMessage(ctx, s, inbox.MediaKey{JID: chat.String(), ID: "incoming-sticker"}); err != nil {
		t.Fatal(err)
	}
	if got, err := FavoriteSticker(ctx, s, 2); err != nil || !proto.Equal(got.GetAudioMessage(), sound) {
		t.Fatalf("favoriting an existing sticker lost its audio or position: %v", err)
	}
}

func TestRevokedMessagesStayRemovedAfterSync(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER);
CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT);`); err != nil {
		t.Fatal(err)
	}
	account := types.NewJID("123", types.DefaultUserServer)
	chat := types.NewJID("456", types.DefaultUserServer)
	s := inbox.Store{DB: db, Account: account.String()}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	client := NewClient(&store.Device{ID: &account}, nil)
	AttachInbox(ctx, client, db, &OncePhotos{}, func(err error) { t.Error(err) }, nil)
	emit := func(event any) {
		t.Helper()
		if client.DangerousInternals().DispatchEvent(event) {
			t.Fatal("sync event failed")
		}
	}
	now := time.Now()
	message := &waE2E.Message{Conversation: new("original")}
	revoke := func(id string) *waE2E.Message {
		return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
			Type: waE2E.ProtocolMessage_REVOKE.Enum(), Key: &waCommon.MessageKey{ID: &id},
		}}
	}
	live := func(id string, body *waE2E.Message) {
		emit(&events.Message{Info: types.MessageInfo{ID: id, Timestamp: now, MessageSource: types.MessageSource{Chat: chat}}, Message: body})
	}
	live("live-deletion", message)
	live("live-notice", revoke("live-deletion"))
	item := func(id string, stamp time.Time, body *waE2E.Message) *waHistorySync.HistorySyncMsg {
		return &waHistorySync.HistorySyncMsg{Message: &waWeb.WebMessageInfo{
			Key:              &waCommon.MessageKey{RemoteJID: new(chat.String()), ID: &id, FromMe: new(false)},
			MessageTimestamp: new(uint64(stamp.Unix())), Message: body,
		}}
	}
	stub := item("stub-deletion", now, nil)
	stub.Message.MessageStubType = waWeb.WebMessageInfo_REVOKE.Enum()
	batch := &events.HistorySync{Data: &waHistorySync.HistorySync{Conversations: []*waHistorySync.Conversation{{
		ID: new(chat.String()), Messages: []*waHistorySync.HistorySyncMsg{
			item("old-notice", now, revoke("protocol-deletion")), stub,
			item("stub-deletion", now.Add(-time.Minute), message), item("live-deletion", now.Add(-time.Minute), message),
			item("protocol-deletion", now.Add(-time.Minute), message), item("keep", now, message),
		},
	}}}}
	emit(batch)
	emit(batch)
	messages, err := s.Messages(ctx, chat.String(), 0)
	if err != nil || len(messages) != 1 || messages[0].ID != "keep" {
		t.Fatalf("history revived deleted messages or stored notices: %+v, err %v", messages, err)
	}
}

func TestLiveTextRepliesSurviveReopen(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir() + "/replies.db"
	open := func() *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { db.Close() })
		return db
	}
	db := open()
	// Start with the pre-reply schema, as an existing installation would.
	if _, err := db.Exec(`
CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER);
CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT);
CREATE TABLE whatsmeow_contacts(our_jid TEXT,their_jid TEXT,full_name TEXT,first_name TEXT,push_name TEXT);
CREATE TABLE ui_messages(account TEXT,jid TEXT,id TEXT,sender TEXT,sender_jid TEXT DEFAULT '',body TEXT,stamp INTEGER,outgoing INTEGER,PRIMARY KEY(account,jid,id));
INSERT INTO whatsmeow_lid_map VALUES('999','222');
INSERT INTO whatsmeow_contacts VALUES('123:4@s.whatsapp.net','222@s.whatsapp.net','Maya','','');`); err != nil {
		t.Fatal(err)
	}
	me := types.NewJID("123", types.DefaultUserServer)
	me.Device = 4
	lid := types.NewJID("333", types.HiddenUserServer)
	group := types.NewJID("456", types.GroupServer)
	peer := types.NewJID("111", types.DefaultUserServer)
	s := inbox.Store{DB: db, Account: me.String()}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	client := NewClient(&store.Device{ID: &me, LID: lid}, nil)
	AttachInbox(ctx, client, db, &OncePhotos{}, func(err error) { t.Error(err) }, nil)
	deliver := func(chat types.JID, id string, info *waE2E.ContextInfo) {
		t.Helper()
		e := &events.Message{
			Info:    types.MessageInfo{ID: id, Timestamp: time.Now().Truncate(time.Hour), PushName: "Sam", MessageSource: types.MessageSource{Chat: chat, Sender: peer, IsGroup: chat == group}},
			Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: new("that one"), ContextInfo: info}},
		}
		if client.DangerousInternals().DispatchEvent(e) {
			t.Fatal("reply event failed")
		}
	}
	deliver(group, "a", nil)
	deliver(group, "a", &waE2E.ContextInfo{Participant: new("999@lid"), StanzaID: new("earlier"), QuotedMessage: &waE2E.Message{Conversation: new("Which?\n" + strings.Repeat("🙂", 100))}})
	deliver(group, "a", nil)
	deliver(peer, "b", &waE2E.ContextInfo{Participant: new(lid.String()), QuotedMessage: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: new("Green or blue?")}}})
	deliver(peer, "c", &waE2E.ContextInfo{Participant: new(peer.String()), QuotedMessage: &waE2E.Message{Conversation: new("Which one?")}})
	deliver(peer, "d", &waE2E.ContextInfo{QuotedMessage: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: new("private")}}})
	check := func() {
		t.Helper()
		msgs, err := s.Messages(ctx, group.String(), 0)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("group messages = %+v, err = %v", msgs, err)
		}
		m := msgs[0]
		if m.Sender != "Sam" || m.Body != "that one" || m.QuoteAuthor != "Maya" || m.QuoteID != "earlier" || m.QuoteText != "Which? "+strings.Repeat("🙂", 46) {
			t.Fatalf("group reply = %+v", m)
		}
		msgs, err = s.Messages(ctx, peer.String(), 0)
		if err != nil || len(msgs) != 3 || msgs[0].Body != "that one" || msgs[0].QuoteText != "" || msgs[1].QuoteAuthor != "Sam" || msgs[2].QuoteJID != inbox.QuoteSelf || msgs[2].QuoteText != "Green or blue?" {
			t.Fatalf("direct replies = %+v, err = %v", msgs, err)
		}
	}
	check()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s.DB = open()
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestVideoPreviewPrivacy(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := inbox.Store{DB: db, Account: "123@s.whatsapp.net"}
	if _, err = db.Exec(inbox.MediaSchema); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"live", "history", "once", "wrapped", "ephemeral"} {
		t.Run(mode, func(t *testing.T) {
			v := &waE2E.VideoMessage{JPEGThumbnail: []byte("preview"), DirectPath: new("/video"), Seconds: new(uint32(65)), ViewOnce: new(mode == "once")}
			e := &events.Message{Message: &waE2E.Message{VideoMessage: v}, IsViewOnce: mode == "wrapped", IsEphemeral: mode == "ephemeral"}
			e.Info.Chat = types.NewJID("456", types.DefaultUserServer)
			e.Info.ID = mode
			if err := captureMedia(ctx, s, db, e, mode == "history"); err != nil {
				t.Fatal(err)
			}
			m, err := s.Media(ctx, inbox.MediaKey{JID: e.Info.Chat.String(), ID: mode})
			if err != nil {
				t.Fatal(err)
			}
			if mode != "live" && mode != "history" {
				if m.Kind != 0 {
					t.Fatal("private video persisted")
				}
				return
			}
			var got waE2E.VideoMessage
			if m.Kind != inbox.VideoKind || string(m.Embedded) != "preview" || proto.Unmarshal(m.Descriptor, &got) != nil || got.GetDirectPath() != "/video" || len(got.GetJPEGThumbnail()) != 0 {
				t.Fatal("video descriptor or preview missing")
			}
		})
	}
}

func TestOutgoingTextReplies(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`CREATE TABLE ui_messages(account,jid,id,outgoing,sender_jid,body)`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	s := inbox.Store{DB: db, Account: "me"}
	account := types.NewJID("123", types.DefaultUserServer)
	account.Device = 4
	device := &store.Device{ID: &account, LID: types.NewJID("567", types.HiddenUserServer)}
	person := types.NewJID("456", types.DefaultUserServer)
	group := types.NewJID("999", types.GroupServer)
	lid := types.NewJID("654", types.HiddenUserServer)
	plain, local, err := outgoingText(ctx, s, device, person, "hi", "")
	if err != nil || plain.GetConversation() != "hi" || local.QuoteID != "" {
		t.Fatalf("plain message: %v", err)
	}
	for _, tc := range []struct {
		id             string
		chat           types.JID
		mine           bool
		sender, author string
	}{
		{"direct", person, false, "", person.String()},
		{"group", group, false, person.String(), person.String()},
		{"self", group, true, "", account.ToNonAD().String()},
		{"hidden", lid, true, "", device.LID.String()},
	} {
		if _, err := db.Exec("INSERT INTO ui_messages VALUES(?,?,?,?,?,?)", "me", tc.chat.String(), tc.id, tc.mine, tc.sender, "Olá\nMundo"); err != nil {
			t.Fatal(err)
		}
		msg, saved, err := outgoingText(ctx, s, device, tc.chat, "resposta", tc.id)
		if err != nil {
			t.Fatal(err)
		}
		text := msg.GetExtendedTextMessage()
		info := text.GetContextInfo()
		if text.GetText() != "resposta" || info.GetStanzaID() != tc.id || info.GetParticipant() != tc.author || info.GetQuotedMessage().GetConversation() != "Olá\nMundo" {
			t.Errorf("%s: %v", tc.id, text)
		}
		echo := inboxMessage(tc.chat.String(), device, &events.Message{Message: msg})
		if saved.QuoteText != "Olá Mundo" || saved.QuoteID != tc.id || saved.QuoteJID != echo.QuoteJID || saved.QuoteText != echo.QuoteText || (saved.QuoteJID == inbox.QuoteSelf) != tc.mine {
			t.Errorf("%s: inconsistent quote %+v", tc.id, saved)
		}
	}
	if _, err := db.Exec("INSERT INTO ui_messages VALUES ('me',?,'unknown',0,'','hello'),('other',?,'foreign',0,'','hello'),('me',?,'once',0,'',?)", group.String(), group.String(), group.String(), ViewOncePhoto); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"direct", "unknown", "foreign", "missing", "once"} {
		if m, _, err := outgoingText(ctx, s, device, group, "no", id); err != ErrReplyUnavailable || m != nil {
			t.Errorf("quoted invalid target %s: %v", id, err)
		}
	}
}
