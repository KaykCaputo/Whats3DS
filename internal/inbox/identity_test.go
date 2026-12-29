//go:build !wasip1 && cgo

package inbox

import (
	"database/sql"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestLatePinIdentities(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER);
 CREATE TABLE whatsmeow_lid_map(lid TEXT PRIMARY KEY,pn TEXT UNIQUE);
 CREATE TABLE whatsmeow_contacts(our_jid TEXT,their_jid TEXT,full_name TEXT,first_name TEXT,push_name TEXT,business_name TEXT);`)
	s := Store{DB: db, Account: "me"}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Init(ctx))
	const alias = "51@lid"
	const pn = "11@s.whatsapp.net"
	must(s.ApplyPin(ctx, alias, true, 20))
	must(s.ApplyPin(ctx, pn, false, 30))
	must(s.Save(ctx, db, Message{JID: alias, ID: "a", Body: "a", Stamp: 5}, true))
	must(s.Save(ctx, db, Message{JID: pn, ID: "b", Body: "b", Stamp: 6}, true))
	must(s.ApplyPin(ctx, "52@lid", false, 44))
	exec(`INSERT INTO ui_pin_overrides VALUES('different','51@lid',1,80);
 INSERT INTO whatsmeow_lid_map VALUES ('51','11'),('52','12');
 CREATE TRIGGER stop BEFORE DELETE ON ui_pin_overrides BEGIN SELECT RAISE(ABORT,'stop'); END`)
	if err := s.Reconcile(ctx); err == nil {
		t.Fatal("trigger should roll back")
	}
	var count int
	must(db.QueryRow("SELECT count(*) FROM ui_chats WHERE account='me'").Scan(&count))
	if count != 2 {
		t.Fatal("partial migration")
	}
	exec("DROP TRIGGER stop")
	for _, want := range []bool{true, true, false, false} {
		got, err := s.ReconcileOne(ctx)
		must(err)
		if got != want {
			t.Fatalf("merged %v want %v", got, want)
		}
	}
	must(s.SaveHistoryPin(ctx, db, alias, 90))
	for _, v := range []struct {
		pin   bool
		stamp int64
		want  bool
	}{{true, 10, false}, {true, 30, false}, {true, 31, true}, {false, 31, false}} {
		must(s.ApplyPin(ctx, alias, v.pin, v.stamp))
		chats, err := s.Chats(ctx, 0, 0, "")
		must(err)
		if len(chats) != 1 || chats[0].JID != pn || chats[0].Pinned != v.want {
			t.Fatalf("pin state %+v: %v", v, chats)
		}
	}
	msgs, err := s.Messages(ctx, pn, 0)
	must(err)
	if len(msgs) != 2 {
		t.Fatal("lost messages")
	}
	must(db.QueryRow("SELECT count(*) FROM ui_pin_overrides WHERE jid LIKE '%@lid'").Scan(&count))
	if count != 1 {
		t.Fatal("auxiliary alias or wrong account")
	}
}
