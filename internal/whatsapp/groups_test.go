//go:build !wasip1 && cgo

package whatsapp

import (
	"database/sql"
	"slices"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"whats3ds/internal/inbox"
)

func TestGroupSubject(t *testing.T) {
	reply := &waBinary.Node{Tag: "iq", Content: []waBinary.Node{{
		Tag: "group", Attrs: waBinary.Attrs{"id": "123", "subject": "Cuadrilla ñ"},
		Content: []waBinary.Node{{Tag: "participant"}},
	}}}
	if got := groupSubject(reply); got != "Cuadrilla ñ" {
		t.Errorf("subject = %q", got)
	}
	for _, reply := range []*waBinary.Node{nil, {Tag: "iq"}, {Tag: "iq", Content: []waBinary.Node{{Tag: "group"}}}} {
		if got := groupSubject(reply); got != "" {
			t.Errorf("empty reply gives %q", got)
		}
	}
}

func TestGroupChangesAndNewMessages(t *testing.T) {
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
	group := types.NewJID("120363041234567890", types.GroupServer)
	s := inbox.Store{DB: db, Account: account.String()}
	if err := s.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	client := NewClient(&store.Device{ID: &account}, nil)
	var arrived []string
	AttachInbox(t.Context(), client, db, &OncePhotos{}, func(err error) { t.Error(err) }, func(jid string, _ *events.Message, _ time.Time, _ time.Duration) { arrived = append(arrived, jid) })
	dispatch := client.DangerousInternals().DispatchEvent
	name := func() (name string) {
		if err := db.QueryRow("SELECT name FROM ui_chats WHERE jid=?", group.String()).Scan(&name); err != nil {
			t.Fatal(err)
		}
		return name
	}
	message := func(id string, mine bool, content *waE2E.Message) {
		dispatch(&events.Message{Info: types.MessageInfo{ID: id, Timestamp: time.Now(), MessageSource: types.MessageSource{
			Chat: group, Sender: types.NewJID("456", types.DefaultUserServer), IsGroup: true, IsFromMe: mine}}, Message: content})
	}
	message("1", false, &waE2E.Message{Conversation: new("Hola")})
	message("1", false, &waE2E.Message{Conversation: new("Hola")})
	message("2", true, &waE2E.Message{Conversation: new("Mine")})
	message("3", false, &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: new("+")}})
	message("4", false, &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_REVOKE.Enum()}})
	if !slices.Equal(arrived, []string{group.String()}) {
		t.Errorf("new messages reported for %q", arrived)
	}
	if got := name(); got != "" {
		t.Errorf("group starts with the name %q", got)
	}
	dispatch(&events.JoinedGroup{GroupInfo: types.GroupInfo{JID: group, GroupName: types.GroupName{Name: "Before"}}})
	if got := name(); got != "Before" {
		t.Errorf("joined group is called %q", got)
	}
	dispatch(&events.GroupInfo{JID: group, Topic: &types.GroupTopic{Topic: "Other change"}})
	dispatch(&events.GroupInfo{JID: group, Name: &types.GroupName{Name: "After"}})
	if got := name(); got != "After" {
		t.Errorf("renamed group is called %q", got)
	}
}
