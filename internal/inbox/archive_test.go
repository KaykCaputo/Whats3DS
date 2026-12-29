//go:build !wasip1 && cgo

package inbox

import (
	"database/sql"
	"fmt"
	"slices"
	"testing"
)

func TestArchivedChatsStayInTheirOwnList(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER);
CREATE TABLE whatsmeow_lid_map(lid TEXT,pn TEXT);
CREATE TABLE whatsmeow_contacts(our_jid TEXT,their_jid TEXT,full_name TEXT,first_name TEXT,push_name TEXT,business_name TEXT);`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	s := Store{DB: db, Account: "me"}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	for i, jid := range []string{"a@s.whatsapp.net", "b@g.us", "c@s.whatsapp.net", "d@s.whatsapp.net", "old@g.us", "num@s.whatsapp.net", "lid@s.whatsapp.net"} {
		if err := s.Save(ctx, db, Message{JID: jid, ID: "1", Body: "Hi", Stamp: int64(100 + i)}, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO whatsmeow_lid_map VALUES('77','lid');
INSERT INTO whatsmeow_chat_settings VALUES('me','old@g.us',0,1),('me','num@s.whatsapp.net',0,1),('me','77@lid',0,1),
('me','a@s.whatsapp.net',1,0),('someone-else','c@s.whatsapp.net',0,1)`); err != nil {
		t.Fatal(err)
	}
	list := func(offset, limit, filter int, search string) (ids []string) {
		t.Helper()
		chats, err := s.ChatPage(ctx, offset, limit, filter, search)
		if err != nil {
			t.Fatal(err)
		}
		for _, chat := range chats {
			ids = append(ids, chat.JID[:len(chat.JID)-len("@g.us")])
		}
		return ids
	}
	for _, test := range []struct {
		filter int
		search string
		want   []string
	}{
		{FilterAll, "", []string{"a@s.whatsapp.net", "d@s.whatsapp.net", "c@s.whatsapp.net", "b@g.us"}},
		{FilterUnread, "", []string{"a@s.whatsapp.net", "d@s.whatsapp.net", "c@s.whatsapp.net", "b@g.us"}},
		{FilterGroups, "", []string{"b@g.us"}},
		{FilterArchived, "", []string{"lid@s.whatsapp.net", "num@s.whatsapp.net", "old@g.us"}},
		{FilterAll, "num", []string{"num@s.whatsapp.net"}},
	} {
		got := list(0, 24, test.filter, test.search)
		for i := range test.want {
			test.want[i] = test.want[i][:len(test.want[i])-len("@g.us")]
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("filter %d, search %q: got %q, want %q", test.filter, test.search, got, test.want)
		}
	}
	if got := list(0, 2, FilterAll, ""); len(got) != 2 || fmt.Sprint(got) != fmt.Sprint(list(0, 24, FilterAll, "")[:2]) {
		t.Errorf("short page = %q", got)
	}
	if got := list(2, 24, FilterAll, ""); !slices.Equal(got, list(0, 24, FilterAll, "")[2:]) {
		t.Errorf("second page = %q", got)
	}
}
