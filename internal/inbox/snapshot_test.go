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

func TestSnapshotQuoteFields(t *testing.T) {
	packet := (View{Messages: []ViewMessage{{Sender: "Sam", QuoteAuthor: "Maya", QuoteText: "Which\none?", Body: "that one", Stamp: "10:00"}, {QuoteSelf: true}}}).Encode()
	const author = 5 + ViewRows*(121+121+6+2) + ViewBodyBytes + ViewSender
	const excerpt = author + ViewSender
	const self = excerpt + ViewQuote
	const stride = ViewBodyBytes + 2*ViewSender + ViewQuote + 8
	if len(packet) != ViewSize || ViewSize != 6897 || string(packet[author:author+5]) != "Maya\x00" || string(packet[excerpt:excerpt+11]) != "Which one?\x00" || packet[self] != 0 || string(packet[self+1:self+6]) != "10:00" || packet[self+stride] != 1 {
		t.Fatal("quote fields do not match the native message layout")
	}
}

func TestVideoSnapshot(t *testing.T) {
	packet := (View{Messages: []ViewMessage{{MediaKind: VideoKind, PreviewSlot: 3}, {MediaKind: 1, PreviewSlot: 2}, {MediaKind: 3, AudioActive: true}}, VideoState: 2}).Encode()
	const start = 5 + ViewRows*(121+121+6+2)
	const stride = ViewBodyBytes + 2*ViewSender + ViewQuote + 6 + 2
	for i, want := range []byte{128 | 8 | 3<<5, 8 | 2<<5, 128 | 3<<3} {
		if got := packet[start+(i+1)*stride-1]; got != want {
			t.Errorf("message %d flags %#x, want %#x", i, got, want)
		}
	}
	if len(packet) != 6897 || packet[len(packet)-11] != 2 {
		t.Fatal("native video state offset mismatch")
	}
}

func TestReuseSnapshotClearsPreviousData(t *testing.T) {
	packet := bytes.Repeat([]byte{0xff}, ViewSize)
	view := View{Selected: -1, Status: "Connected"}
	view.EncodeInto(packet)
	if !bytes.Equal(packet, view.Encode()) {
		t.Fatal("stale text or flags after reusing the view buffer")
	}
}
