package inbox

import (
	"encoding/binary"
	"strings"
	"unicode"
)

// Snapshot is a bounded, byte-oriented ABI for the shared native demo renderer.
// All fields have byte alignment; keep native/link/view.h in sync.
const ViewRows = 4
const ViewMessages = 6
const ViewMediaSlots = 3
const ViewStickerSlots = 6
const ViewPreviewSlots = ViewMediaSlots + ViewStickerSlots
const ViewText = 120
const ViewDraft = 501
const ViewBodyRunes = 128
const ViewBodyBytes = ViewBodyRunes*4 + 1
const ViewSender = 65
const ViewQuote = 193
const AvatarStride = 1 + AvatarSide*AvatarSide*3
const ViewAvatarSize = ViewRows * AvatarStride
const MediaStride = 1 + PreviewSide*PreviewSide*4
const ActiveAvatarOffset = ViewAvatarSize + ViewPreviewSlots*MediaStride
const ViewPhotoSize = ActiveAvatarOffset + AvatarStride
const ViewSize = 5 + ViewRows*(121+121+6+2) + ViewMessages*(ViewBodyBytes+2*ViewSender+ViewQuote+6+2) + 2*121 + ViewDraft + 1 + 24 + 48 + 2 + 10

type ViewChat struct {
	Name, Preview, Stamp    string
	Unread                  int
	Group, Pinned, Outgoing bool
}
type ViewMessage struct {
	Body, Stamp, Sender    string
	QuoteAuthor, QuoteText string
	QuoteSelf              bool
	Mine                   bool
	Receipt                ReceiptState
	MediaKind              uint8
	PreviewSlot            uint8 // one-based, zero when no preview is loaded
	AudioActive            bool
}
type View struct {
	Chats                 []ViewChat
	Messages              []ViewMessage // oldest first
	Selected, Filter      int
	Online                bool
	Status, Draft         string
	ActiveName            string
	ActiveGroup           bool
	SearchResults         bool
	SearchPrevious        bool
	SearchNext            bool
	ViewOnceOpen          bool
	ViewerOpen            bool
	Version, UpdateStatus string
	CanUpdate             bool
	TextCursor            uint32
	TextEarlier           bool
	TextLater             bool
	TextFromEnd           bool
	Attachment            uint8
	StickerCount          uint8
	StickerFocus          uint8
	StickerPreviousPage   bool
	StickerSection        uint8
	StickerUnavailable    uint8
	StickerNextPage       bool
	AudioAvailable        bool
	AudioPlaying          bool
	AudioLoading          bool
	AudioModifier         bool
	AudioProgress         uint8
	CameraPhoto           bool
	FrontCamera           bool
	CameraReady           bool
	CanSavePhoto          bool
	VideoState            uint8
}

func (v View) Encode() []byte {
	b := make([]byte, ViewSize)
	v.EncodeInto(b)
	return b
}

func (v View) EncodeInto(b []byte) {
	clear(b[:ViewSize])
	rows, messages := min(len(v.Chats), ViewRows), min(len(v.Messages), ViewMessages)
	b[0], b[1], b[2] = byte(rows), 255, byte(min(max(v.Filter, 0), FilterArchived))
	if v.Selected >= 0 && v.Selected < rows {
		b[1] = byte(v.Selected)
	}
	if v.Online {
		b[3] = 1
	}
	b[4] = byte(messages)
	at := 5
	put := func(s string, n int) {
		copy(b[at:at+n-1], Limit(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, s), n-1))
		at += n
	}
	for i := 0; i < ViewRows; i++ {
		var c ViewChat
		if i < rows {
			c = v.Chats[i]
		}
		put(c.Name, 121)
		put(c.Preview, 121)
		put(c.Stamp, 6)
		b[at] = byte(min(max(c.Unread, 0), 255))
		if c.Group {
			b[at+1] = 1
		}
		if c.Outgoing {
			b[at+1] |= 4
		}
		if c.Pinned {
			b[at+1] |= 2
		}
		at += 2
	}
	for i := 0; i < ViewMessages; i++ {
		var m ViewMessage
		if i < messages {
			m = v.Messages[i]
		}
		body := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) && r != '\n' {
				return ' '
			}
			return r
		}, m.Body)
		copy(b[at:at+ViewBodyBytes-1], Limit(body, ViewBodyBytes-1))
		at += ViewBodyBytes
		put(m.Sender, ViewSender)
		put(m.QuoteAuthor, ViewSender)
		put(m.QuoteText, ViewQuote)
		if m.QuoteSelf {
			b[at] = 1
		}
		at++
		put(m.Stamp, 6)
		if m.Mine {
			b[at] = 1 | byte(m.Receipt)<<1
		}
		if m.MediaKind == VideoKind {
			// Image slots reuse the audio-active bit for video.
			b[at] |= 1<<3 | 128
		} else if m.MediaKind <= 3 {
			b[at] |= m.MediaKind << 3
		}
		if m.PreviewSlot <= ViewMediaSlots {
			b[at] |= m.PreviewSlot << 5
		}
		if m.AudioActive {
			b[at] |= 128
		}
		at++
	}
	put(v.Status, 121)
	put(v.Draft, ViewDraft)
	put(v.ActiveName, 121)
	if v.ActiveGroup {
		b[at] = 1
	}
	if v.ViewOnceOpen {
		b[at] |= 2
	}
	if v.ViewerOpen {
		b[at] |= 4
	}
	if v.SearchResults {
		b[at] |= 8
	}
	if v.SearchPrevious {
		b[at] |= 16
	}
	if v.SearchNext {
		b[at] |= 32
	}
	at++
	put(v.Version, 24)
	put(v.UpdateStatus, 48)
	if v.CanUpdate {
		b[at] = 1
	}
	at++
	b[at] = v.VideoState
	at++
	binary.LittleEndian.PutUint32(b[at:], v.TextCursor)
	at += 4
	if v.TextEarlier {
		b[at] |= 1
	}
	if v.TextLater {
		b[at] |= 2
	}
	if v.TextFromEnd {
		b[at] |= 4
	}
	if v.StickerPreviousPage {
		b[at] |= 8
	}
	if v.StickerNextPage {
		b[at] |= 16
	}
	b[at] |= (v.StickerSection & 3) << 5
	b[at+1] = v.Attachment
	if v.AudioAvailable {
		b[at+2] |= 1
	}
	if v.AudioPlaying {
		b[at+2] |= 2
	}
	if v.AudioLoading {
		b[at+2] |= 4
	}
	if v.AudioModifier {
		b[at+2] |= 8
	}
	if v.CameraPhoto {
		b[at+2] |= 16
	}
	if v.CanSavePhoto {
		b[at+2] |= 32
	}
	if v.FrontCamera {
		b[at+2] |= 64
	}
	if v.CameraReady {
		b[at+2] |= 128
	}
	b[at+3] = v.AudioProgress
	if v.StickerUnavailable != 0 {
		b[at+3] = v.StickerUnavailable
	}
	b[at+4], b[at+5] = v.StickerCount, v.StickerFocus
}

// PutViewAvatar writes a fixed-size slot. A missing photo is represented by a
// zero presence byte, not by a black thumbnail.
func PutViewAvatar(packet []byte, row int, rgb []byte) {
	if (len(packet) != ViewAvatarSize && len(packet) != ViewPhotoSize) || row < 0 || (row >= ViewRows && (len(packet) != ViewPhotoSize || row != ViewRows+ViewMessages)) {
		return
	}
	at := row * AvatarStride
	if row == ViewRows+ViewMessages {
		at = ActiveAvatarOffset
	}
	slot := packet[at : at+AvatarStride]
	clear(slot)
	if len(rgb) != AvatarStride-1 {
		return
	}
	slot[0] = 1
	copy(slot[1:], rgb)
}

// PutViewMedia distinguishes current RGBA previews from cached RGB thumbnails.
func PutViewMedia(packet []byte, row int, preview []byte) {
	if len(packet) != ViewPhotoSize || row < 0 || row >= ViewPreviewSlots {
		return
	}
	at := ViewAvatarSize + row*MediaStride
	switch len(preview) {
	case MediaStride - 1:
		packet[at] = 2
	case AvatarStride - 1:
		packet[at] = 1
	default:
		return
	}
	copy(packet[at+1:at+MediaStride], preview)
}
