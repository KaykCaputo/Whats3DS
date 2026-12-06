package inbox

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

func TestSnapshotEncodesConversationTextWindow(t *testing.T) {
	body := strings.Repeat("🙂", ViewBodyRunes-1) + "\n"
	got := (View{
		Messages:    []ViewMessage{{Body: body, Sender: "Maya"}},
		TextCursor:  0x12345678,
		TextEarlier: true,
		TextFromEnd: true,
	}).Encode()

	const firstMessage = 5 + ViewRows*(121+121+6+2)
	if text := string(bytes.TrimRight(got[firstMessage:firstMessage+ViewBodyBytes], "\x00")); text != body {
		t.Fatalf("encoded message has %d bytes, want %d", len(text), len(body))
	}
	if sender := string(bytes.TrimRight(got[firstMessage+ViewBodyBytes:firstMessage+ViewBodyBytes+ViewSender], "\x00")); sender != "Maya" {
		t.Fatalf("encoded sender = %q, want Maya", sender)
	}
	if cursor := binary.LittleEndian.Uint32(got[len(got)-5:]); cursor != 0x12345678 {
		t.Fatalf("text cursor = %#x, want 0x12345678", cursor)
	}
	if flags := got[len(got)-1]; flags != 5 {
		t.Fatalf("text flags = %d, want 5", flags)
	}
}
