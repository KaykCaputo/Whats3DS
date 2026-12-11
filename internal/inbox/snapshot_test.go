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
	if cursor := binary.LittleEndian.Uint32(got[len(got)-10:]); cursor != 0x12345678 {
		t.Fatalf("text cursor = %#x, want 0x12345678", cursor)
	}
	if flags := got[len(got)-6]; flags != 5 {
		t.Fatalf("text flags = %d, want 5", flags)
	}
}

func TestStickerGallerySnapshot(t *testing.T) {
	packet := (View{StickerCount: 6, StickerFocus: 4, StickerNextPage: true, StickerSection: 2}).Encode()
	if packet[len(packet)-2] != 6 || packet[len(packet)-1] != 4 || packet[len(packet)-6] != 16|(2<<5) {
		t.Fatal("gallery count, focus, section or pagination missing in native snapshot")
	}
	photos := make([]byte, ViewPhotoSize)
	PutViewAvatar(photos, ViewRows+ViewMessages, bytes.Repeat([]byte{7}, AvatarStride-1))
	for slot := range ViewStickerSlots {
		PutViewMedia(photos, slot, bytes.Repeat([]byte{byte(slot + 1)}, PreviewBytes))
		start := ViewAvatarSize + slot*MediaStride
		if photos[start] != 2 || photos[start+1] != byte(slot+1) {
			t.Fatalf("sticker slot %d missing", slot)
		}
	}
	if photos[ActiveAvatarOffset] != 1 || photos[ActiveAvatarOffset+1] != 7 {
		t.Fatal("gallery overwrote the active chat avatar")
	}
}
