//go:build !wasip1 && cgo

package inbox

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestSearchMessages(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	if _, err = db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER)"); err != nil {
		t.Fatal(err)
	}
	s := Store{DB: db, Account: "me"}
	if err = s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	add := func(account, chat, id, text string) {
		t.Helper()
		owner := Store{DB: db, Account: account}
		if _, err := owner.InsertMessage(ctx, db, Message{JID: chat, ID: id, Body: text, Sender: "Ana", Outgoing: id == "4", Stamp: 10}); err != nil {
			t.Fatal(err)
		}
	}
	add("other", "here", "5", "hello")
	add("me", "elsewhere", "5", "hello")
	for _, id := range []string{"0", "1", "2", "3"} {
		add("me", "here", id, "hello "+id)
	}
	add("me", "here", "4", strings.Repeat("界", ViewBodyRunes*2+1)+"Hello 100%_\nthere"+strings.Repeat("x", 4096))
	hits, more, err := s.SearchMessages(ctx, "here", " hello ", 0)
	if err != nil || !more || len(hits) != ViewRows || hits[0].ID != "4" || hits[0].Part != 2 || !hits[0].Outgoing || hits[1].Sender != "Ana" || !strings.Contains(hits[0].Excerpt, "Hello 100%_ there") || len(hits[0].Excerpt) > 400 {
		t.Fatalf("first page %+v more=%v err=%v", hits, more, err)
	}
	last, more, err := s.SearchMessages(ctx, "here", "hello", ViewRows)
	if err != nil || more || len(last) != 1 || last[0].ID != "0" {
		t.Fatalf("last page %+v more=%v err=%v", last, more, err)
	}
	for query, want := range map[string]int{"%_": 1, " ": 0, "missing": 0} {
		got, _, err := s.SearchMessages(ctx, "here", query, 0)
		if err != nil || len(got) != want {
			t.Fatalf("%q: %v %v", query, got, err)
		}
	}
	add("me", "here", "6", "incoming")
	offset, err := s.MessageOffset(ctx, "here", hits[0].ID)
	if err != nil || offset != 1 {
		t.Fatalf("offset=%d err=%v", offset, err)
	}
	msgs, err := s.Messages(ctx, "here", offset)
	if err != nil || len(msgs) == 0 || msgs[0].ID != "4" {
		t.Fatalf("jump: %v %v", msgs, err)
	}
	part, err := s.MessageText(ctx, msgs[0], hits[0].Part)
	if err != nil || !strings.Contains(part, "Hello") {
		t.Fatalf("part=%q err=%v", part, err)
	}
	if _, err = s.MessageOffset(ctx, "here", "5"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing hit: %v", err)
	}
}
