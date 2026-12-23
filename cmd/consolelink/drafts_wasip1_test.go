package main

import (
	"errors"
	"testing"

	"whats3ds/internal/whatsapp"
)

func TestChatDrafts(t *testing.T) {
	d := make(chatDrafts)
	d.set("one", "Olá")
	sent := d["one"]
	d.set("two", "Olá")
	d.finish("one", sent, errors.New("offline"))
	if d["one"] != sent || d["two"] != sent {
		t.Fatal("failed send lost a draft")
	}
	d.finish("one", sent, nil)
	if d["one"] != "" || d["two"] != sent {
		t.Fatal("send cleared the wrong chat")
	}
	d.set("two", "edited")
	d.finish("two", sent, nil)
	if d["two"] != "edited" {
		t.Fatal("late send cleared newer text")
	}
	d.move("two", "canonical")
	if d["canonical"] != "edited" || len(d) != 1 {
		t.Fatal("draft lost during chat merge")
	}
	d.finish("canonical", "edited", whatsapp.ErrLocalAfterSend)
	if len(d) != 0 {
		t.Fatal("confirmed send retained its draft")
	}
	d.set("three", "text")
	d.set("three", "")
	if len(d) != 0 {
		t.Fatal("empty draft retained")
	}
}
