//go:build !wasip1 && cgo

package inbox

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
)

func TestGroupsNeverShowTheirAddress(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,muted_until INTEGER DEFAULT 0,pinned INTEGER DEFAULT 0,archived INTEGER DEFAULT 0);
CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT);
CREATE TABLE whatsmeow_contacts(our_jid TEXT,their_jid TEXT,full_name TEXT,first_name TEXT,push_name TEXT,business_name TEXT);`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	s := Store{DB: db, Account: "me"}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	for i, jid := range []string{"120363041234567890@g.us", "120363049999999999@g.us", "34600111222@s.whatsapp.net", "99887766@lid"} {
		if err := s.Save(ctx, db, Message{JID: jid, ID: "1", Body: "Hi", Stamp: int64(100 + i)}, true); err != nil {
			t.Fatal(err)
		}
	}
	names := func() (names []string) {
		t.Helper()
		chats, err := s.Chats(ctx, 0, FilterAll, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, chat := range chats {
			if strings.Contains(chat.Name, "@") {
				t.Errorf("chat shows its address: %q", chat.Name)
			}
			names = append(names, chat.Name)
		}
		return names
	}
	if got, want := names(), []string{UnknownContact, "+34600111222", UnnamedGroup, UnnamedGroup}; !slices.Equal(got, want) {
		t.Fatalf("names = %q, want %q", got, want)
	}
	missing, err := s.UnnamedGroups(ctx)
	if err != nil || !slices.Equal(missing, []string{"120363049999999999@g.us", "120363041234567890@g.us"}) {
		t.Fatalf("unnamed groups = %q, %v", missing, err)
	}
	if err := s.Name(ctx, db, missing[0], "Cuadrilla", 4); err != nil {
		t.Fatal(err)
	}
	if got := names(); got[2] != "Cuadrilla" {
		t.Errorf("named group shows %q", got[2])
	}
	if missing, err = s.UnnamedGroups(ctx); err != nil || len(missing) != 1 {
		t.Errorf("unnamed groups = %q, %v", missing, err)
	}
}

func TestAlertsSkipQuietChats(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,muted_until INTEGER DEFAULT 0,pinned INTEGER DEFAULT 0,archived INTEGER DEFAULT 0);
CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT);
CREATE TABLE whatsmeow_contacts(our_jid TEXT,their_jid TEXT,full_name TEXT,first_name TEXT,push_name TEXT,business_name TEXT);
INSERT INTO whatsmeow_lid_map VALUES('77','lid'),('88','ana');
INSERT INTO whatsmeow_contacts(our_jid,their_jid,full_name) VALUES('me','88@lid','Ana');
INSERT INTO whatsmeow_chat_settings(our_jid,chat_jid,muted_until,archived) VALUES
('me','forever@g.us',-1,0),('me','later@g.us',2000,0),('me','over@g.us',500,0),('me','archived@g.us',0,1),('me','77@lid',-1,0),('other','ana@s.whatsapp.net',-1,0)`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	s := Store{DB: db, Account: "me"}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	for _, jid := range []string{"forever@g.us", "later@g.us", "over@g.us", "archived@g.us", "lid@s.whatsapp.net", "ana@s.whatsapp.net"} {
		if err := s.Save(ctx, db, Message{JID: jid, ID: "1", Body: "Hi", Stamp: 100}, true); err != nil {
			t.Fatal(err)
		}
	}
	for jid, want := range map[string]string{
		"forever@g.us": "", "later@g.us": "", "over@g.us": UnnamedGroup, "archived@g.us": "",
		"lid@s.whatsapp.net": "", "77@lid": "", "ana@s.whatsapp.net": "Ana", "88@lid": "Ana", "nobody@g.us": "",
	} {
		if got, count, err := s.Alert(ctx, jid, 1000); err != nil || got != want || (count > 0) != (want != "") {
			t.Errorf("%s: alert %q, %v; want %q", jid, got, err, want)
		}
	}
}
