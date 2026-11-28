package inbox

import (
	"strings"
	"unicode"
)

// Snapshot is a bounded, byte-oriented ABI for the shared native demo renderer.
// All fields have byte alignment; keep native/link/view.h in sync.
const ViewRows = 3
const ViewMessages = 6
const ViewText = 120
const AvatarStride = 1 + AvatarSide*AvatarSide*3
const ViewAvatarSize = ViewRows * AvatarStride
const ViewPhotoSize = (ViewRows + ViewMessages + 1) * AvatarStride
const ViewSize = 5 + ViewRows*(121+121+6+2) + ViewMessages*(121+6+1) + 3*121 + 1

type ViewChat struct {
	Name, Preview, Stamp string
	Unread               int
	Group, Pinned        bool
}
type ViewMessage struct {
	Body, Stamp string
	Mine        bool
}
type View struct {
	Chats            []ViewChat
	Messages         []ViewMessage // oldest first
	Selected, Filter int
	Online           bool
	Status, Draft    string
	ActiveName       string
	ActiveGroup      bool
}

func (v View) Encode() []byte {
	b := make([]byte, ViewSize)
	rows, messages := min(len(v.Chats), ViewRows), min(len(v.Messages), ViewMessages)
	b[0], b[1], b[2] = byte(rows), 255, byte(min(max(v.Filter, 0), 2))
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
		put(m.Body, 121)
		put(m.Stamp, 6)
		if m.Mine {
			b[at] = 1
		}
		at++
	}
	put(v.Status, 121)
	put(v.Draft, 121)
	put(v.ActiveName, 121)
	if v.ActiveGroup {
		b[at] = 1
	}
	return b
}

// PutViewAvatar writes a fixed-size slot. A missing photo is represented by a
// zero presence byte, not by a black thumbnail.
func PutViewAvatar(packet []byte, row int, rgb []byte) {
	if (len(packet) != ViewAvatarSize && len(packet) != ViewPhotoSize) || row < 0 || row >= len(packet)/AvatarStride {
		return
	}
	at := row * AvatarStride
	slot := packet[at : at+AvatarStride]
	clear(slot)
	if len(rgb) != AvatarStride-1 {
		return
	}
	slot[0] = 1
	copy(slot[1:], rgb)
}
