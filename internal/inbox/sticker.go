package inbox

import (
	"encoding/binary"
	"errors"
)

// StickerPreview displays the first frame of an animated WebP on a 3DS.
func StickerPreview(data []byte) ([]byte, error) {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return Preview(data)
	}
	for pos := 12; pos <= len(data)-8; {
		size := binary.LittleEndian.Uint32(data[pos+4:])
		if uint64(size) > uint64(len(data)-pos-8) {
			break
		}
		frame := data[pos+8 : pos+8+int(size)]
		switch string(data[pos : pos+4]) {
		case "VP8 ", "VP8L":
			return Preview(data)
		case "ANMF":
			if len(frame) < 24 {
				break
			}
			// The frame header stores width and height minus one as 24-bit LE.
			w := int(frame[6]) | int(frame[7])<<8 | int(frame[8])<<16
			h := int(frame[9]) | int(frame[10])<<8 | int(frame[11])<<16
			if w >= 640 || h >= 640 {
				return nil, errors.New("sticker frame exceeds preview budget")
			}
			chunks := frame[16:]
			header := 12
			if string(chunks[:4]) == "ALPH" {
				header += 18 // VP8X advertises the separate alpha plane.
			}
			still := make([]byte, header+len(chunks))
			copy(still, "RIFF")
			binary.LittleEndian.PutUint32(still[4:], uint32(len(still)-8))
			copy(still[8:], "WEBP")
			if header > 12 {
				copy(still[12:], "VP8X")
				still[16], still[20] = 10, 0x10
				copy(still[24:30], frame[6:12])
			}
			copy(still[header:], chunks)
			return Preview(still)
		}
		pos += 8 + int(size) + int(size&1)
	}
	return nil, errors.New("no decodable sticker frame")
}
