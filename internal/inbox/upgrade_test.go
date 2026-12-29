//go:build !wasip1 && cgo

package inbox

import (
	"bytes"
	"database/sql"
	"path/filepath"
	"testing"
)

const schemaV023 = `CREATE TABLE whatsmeow_lid_map(lid TEXT PRIMARY KEY,pn TEXT UNIQUE NOT NULL);
CREATE TABLE whatsmeow_contacts(our_jid TEXT,their_jid TEXT,full_name TEXT,first_name TEXT,push_name TEXT,business_name TEXT,PRIMARY KEY(our_jid,their_jid));
CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,muted_until BIGINT NOT NULL DEFAULT 0,pinned BOOLEAN NOT NULL DEFAULT false,archived BOOLEAN NOT NULL DEFAULT false,PRIMARY KEY(our_jid,chat_jid));
CREATE TABLE IF NOT EXISTS ui_chats (account TEXT NOT NULL, jid TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', rank INTEGER NOT NULL DEFAULT 0, updated INTEGER NOT NULL DEFAULT 0, unread INTEGER NOT NULL DEFAULT 0, avatar BLOB, avatar_checked INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(account,jid));
CREATE TABLE IF NOT EXISTS ui_messages (account TEXT NOT NULL, jid TEXT NOT NULL, id TEXT NOT NULL, sender TEXT NOT NULL, sender_jid TEXT NOT NULL DEFAULT '', quote_id TEXT NOT NULL DEFAULT '', quote_jid TEXT NOT NULL DEFAULT '', quote_text TEXT NOT NULL DEFAULT '', body TEXT NOT NULL, stamp INTEGER NOT NULL, outgoing INTEGER NOT NULL, PRIMARY KEY(account,jid,id));
CREATE INDEX IF NOT EXISTS ui_messages_order ON ui_messages(account,jid,stamp DESC,id DESC);
CREATE INDEX IF NOT EXISTS ui_messages_expiration ON ui_messages(stamp);
CREATE TABLE IF NOT EXISTS ui_favorite_stickers (account TEXT NOT NULL, hash BLOB NOT NULL, descriptor BLOB, position INTEGER NOT NULL DEFAULT 0, action_stamp INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(account,hash));
CREATE TABLE IF NOT EXISTS ui_sticker_catalog_sync (account TEXT PRIMARY KEY, version INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS ui_recent_stickers (account TEXT NOT NULL, hash BLOB NOT NULL, descriptor BLOB NOT NULL, stamp INTEGER NOT NULL, PRIMARY KEY(account,hash));
CREATE INDEX IF NOT EXISTS ui_sticker_recency ON ui_recent_stickers(account,stamp DESC,hash);
CREATE TABLE IF NOT EXISTS ui_history_pins (account TEXT NOT NULL, jid TEXT NOT NULL, pin INTEGER NOT NULL, PRIMARY KEY(account,jid));
CREATE TABLE IF NOT EXISTS ui_companion_recovery (account TEXT NOT NULL,source TEXT NOT NULL,PRIMARY KEY(account,source));
CREATE TABLE IF NOT EXISTS ui_contact_sync (account TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS ui_pin_sync (account TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS ui_pin_overrides (account TEXT NOT NULL,jid TEXT NOT NULL,pinned INTEGER NOT NULL,stamp INTEGER NOT NULL,PRIMARY KEY(account,jid));
CREATE TABLE IF NOT EXISTS ui_opened_photos (account TEXT NOT NULL,id TEXT NOT NULL,PRIMARY KEY(account,id));
CREATE TABLE IF NOT EXISTS ui_receipts (account TEXT NOT NULL,jid TEXT NOT NULL,id TEXT NOT NULL,state INTEGER NOT NULL,PRIMARY KEY(account,jid,id));
CREATE TABLE IF NOT EXISTS ui_read_state (account TEXT NOT NULL,jid TEXT NOT NULL,read_through INTEGER NOT NULL DEFAULT 0,history_at INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(account,jid));
CREATE TABLE IF NOT EXISTS ui_deletions (account TEXT NOT NULL,jid TEXT NOT NULL,id TEXT NOT NULL,stamp INTEGER NOT NULL,PRIMARY KEY(account,jid,id));
CREATE TABLE IF NOT EXISTS ui_deletion_sync (account TEXT PRIMARY KEY);
CREATE INDEX IF NOT EXISTS ui_positive_history_pins ON ui_history_pins(account,jid) WHERE pin>0;
CREATE INDEX IF NOT EXISTS ui_positive_pin_overrides ON ui_pin_overrides(account,jid) WHERE pinned;
CREATE INDEX IF NOT EXISTS ui_positive_chat_settings ON whatsmeow_chat_settings(our_jid,chat_jid) WHERE pinned;
CREATE INDEX IF NOT EXISTS ui_chats_order ON ui_chats(account,updated DESC,jid);`

func TestUpgradeKeepsSavedConversations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "device.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	photo := bytes.Repeat([]byte{7}, AvatarStride-1)
	if _, err := db.Exec(schemaV023 + MediaSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ui_chats(account,jid,name,rank,updated,unread,avatar,avatar_checked) VALUES('me','1@s.whatsapp.net','Ana',4,200,3,?1,150)`, photo); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ui_chats(account,jid,name,rank,updated,unread) VALUES('me','2@g.us','Familia',4,100,0);
INSERT INTO ui_messages(account,jid,id,sender,body,stamp,outgoing) VALUES('me','1@s.whatsapp.net','a','Ana','Hola, mañana?',200,0),('me','2@g.us','b','Leo','Vale',100,0);
INSERT INTO whatsmeow_chat_settings(our_jid,chat_jid,archived) VALUES('me','2@g.us',1)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		db, err = sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		ctx := t.Context()
		s := Store{DB: db, Account: "me"}
		if err := s.Init(ctx); err != nil {
			t.Fatal(err)
		}
		chats, err := s.Chats(ctx, 0, FilterAll, "")
		if err != nil || len(chats) != 1 || chats[0].Name != "Ana" || chats[0].Unread != 3 || chats[0].Preview != "Hola, mañana?" {
			t.Fatalf("chats = %+v, %v", chats, err)
		}
		archived, err := s.Chats(ctx, 0, FilterArchived, "")
		if err != nil || len(archived) != 1 || archived[0].Name != "Familia" {
			t.Fatalf("archived = %+v, %v", archived, err)
		}
		saved, checked, err := s.Avatar(ctx, "1@s.whatsapp.net")
		if err != nil || !bytes.Equal(saved, photo) || checked != 150 {
			t.Fatalf("profile photo lost: %d bytes, %v", len(saved), err)
		}
		msgs, err := s.Messages(ctx, "2@g.us", 0)
		if err != nil || len(msgs) != 1 || msgs[0].Body != "Vale" {
			t.Fatalf("messages = %+v, %v", msgs, err)
		}
		if err := s.SaveClockZone(ctx, 3600); err != nil {
			t.Fatal(err)
		}
		if zone, err := s.ClockZone(ctx); err != nil || zone != 3600 {
			t.Fatalf("zone = %d, %v", zone, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
