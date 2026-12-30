//go:build !wasip1 && cgo

package whatsapp

import (
	"database/sql"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"whats3ds/internal/inbox"
)

func TestSessionFailure(t *testing.T) {
	for _, tc := range []struct {
		event             any
		terminal, revoked bool
	}{
		{&events.LoggedOut{}, true, true}, {&events.StreamReplaced{}, true, false}, {&events.ClientOutdated{}, true, false},
		{&events.TemporaryBan{}, true, false}, {&events.Disconnected{}, false, false}, {&events.Connected{}, false, false},
	} {
		err := SessionFailure(tc.event)
		if (err != nil) != tc.terminal || (err == ErrRevoked) != tc.revoked {
			t.Errorf("wrong transition for %T", tc.event)
		}
	}
}

func TestRecoverLinkedCompanion(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT); INSERT INTO whatsmeow_lid_map VALUES('77','123');
 CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER)`)
	ctx := t.Context()
	s := inbox.Store{DB: db, Account: "123:2@s.whatsapp.net"}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	exec(`INSERT INTO ui_chats(account,jid,avatar) VALUES ('77:1@lid','a',x'02'),('99:1@lid','a',x'03')`)
	exec(`INSERT INTO ui_messages(account,jid,id,sender,body,stamp,outgoing) VALUES
 ('77:1@lid','a','new','','body',?1,1),('77:1@lid','a','once','','once',?1,0),
 ('77:1@lid','a','old','','old',1,0),('99:1@lid','a','other','','other',?1,0)`, now)
	exec(`INSERT INTO ui_opened_photos VALUES ('77:1@lid','once');
 INSERT INTO ui_media(account,jid,id,kind) SELECT account,jid,id,1 FROM ui_messages;
 INSERT INTO ui_receipts SELECT account,jid,id,2 FROM ui_messages;
 INSERT INTO ui_read_state VALUES ('77:1@lid','a',unixepoch(),1);
 CREATE TRIGGER fail BEFORE INSERT ON ui_receipts BEGIN SELECT RAISE(ABORT,'stop'); END;`)
	owner := types.NewJID("123", types.DefaultUserServer)
	if RecoverLocalHistory(ctx, s, owner) == nil {
		t.Fatal("expected interruption")
	}
	count := func(table string, want int) {
		t.Helper()
		var n int
		if err := db.QueryRow("SELECT count(*) FROM "+table+" WHERE account=?", s.Account).Scan(&n); err != nil || n != want {
			t.Fatalf("%s count=%d err=%v", table, n, err)
		}
	}
	count("ui_messages", 0)
	count("ui_companion_recovery", 0)
	exec("DROP TRIGGER fail")
	for _, who := range []types.JID{types.NewJID("77", types.HiddenUserServer), owner} {
		if err := RecoverLocalHistory(ctx, s, who); err != nil {
			t.Fatal(err)
		}
		count("ui_messages", 2)
		count("ui_media", 1)
		count("ui_receipts", 2)
		count("ui_read_state", 1)
		count("ui_opened_photos", 1)
		count("ui_companion_recovery", 1)
	}
}

func TestRevocationDeletesProtocolStateAndKeepsLocalInbox(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite3", ":memory:?_foreign_keys=on")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	devices := sqlstore.NewWithDB(db, "sqlite3", nil)
	must(devices.Upgrade(ctx))
	device := devices.NewDevice()
	id := types.NewJID("123", types.DefaultUserServer)
	id.Device = 1
	device.ID = &id
	device.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte{1}, AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
	must(device.Save(ctx))
	must(device.Sessions.PutSession(ctx, "fixture", []byte{1}))
	s := inbox.Store{DB: db, Account: id.String()}
	must(s.Init(ctx))
	must(s.Save(ctx, db, inbox.Message{JID: "chat", ID: "1", Stamp: time.Now().Unix(), Body: "fixture"}, true))
	must(device.Delete(ctx))
	must(device.Delete(ctx))
	if !device.Deleted || device.ID != nil {
		t.Fatal("revoked device still active")
	}
	var remaining int
	must(db.QueryRow("SELECT (SELECT count(*) FROM whatsmeow_device)+(SELECT count(*) FROM whatsmeow_sessions)").Scan(&remaining))
	if remaining != 0 {
		t.Fatal("protocol state survived removal")
	}
	id.Device = 2
	s.Account = id.String()
	must(RecoverLocalHistory(ctx, s, id))
	msgs, err := s.Messages(ctx, "chat", 0)
	must(err)
	if len(msgs) != 1 || msgs[0].ID != "1" {
		t.Fatal("lost local message after device removal")
	}
}

func TestSavedDeviceSurvivesReopenAndInterruptedUpdate(t *testing.T) {
	path := t.TempDir() + "/device.sqlite?_foreign_keys=on&_synchronous=FULL"
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	id := types.NewJID("123", types.DefaultUserServer)
	id.Device = 1
	for i := 0; i < 3; i++ {
		db, err := sql.Open("sqlite3", path)
		must(err)
		db.SetMaxOpenConns(1)
		store := sqlstore.NewWithDB(db, "sqlite3", nil)
		must(store.Upgrade(ctx))
		device, err := store.GetFirstDevice(ctx)
		must(err)
		if i == 0 {
			device.ID = &id
			device.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte{1}, AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
			must(device.Save(ctx))
			must(device.Sessions.PutSession(ctx, "fixture", []byte{1}))
		} else {
			if device.ID == nil || *device.ID != id {
				t.Fatal("device not restored")
			}
			data, err := device.Sessions.GetSession(ctx, "fixture")
			must(err)
			if len(data) != 1 || data[0] != 1 {
				t.Fatal("session not restored")
			}
		}
		if i == 1 {
			_, err = db.Exec("BEGIN IMMEDIATE; DELETE FROM whatsmeow_device")
			must(err)
		}
		must(db.Close())
	}
}
