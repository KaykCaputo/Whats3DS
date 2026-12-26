package whatsapp

import "encoding/binary"

// SoundAttachment sends an SD recording as ordinary WhatsApp audio.
const SoundAttachment = 4

// mp4Box returns the payload at a fixed box path without copying sample data.
func mp4Box(data []byte, path ...string) []byte {
	for _, name := range path {
		for {
			if len(data) < 8 {
				return nil
			}
			size := int(binary.BigEndian.Uint32(data))
			if size == 0 {
				size = len(data)
			}
			if size < 8 || size > len(data) {
				return nil
			}
			if string(data[4:8]) == name {
				data = data[8:size]
				break
			}
			data = data[size:]
		}
	}
	return data
}

// SoundSeconds checks the M4A container and rounds up short clips to whole seconds.
// Zero indicates an unsupported or incomplete recording.
func SoundSeconds(data []byte) uint32 {
	if len(data) > voiceMax || len(mp4Box(data, "ftyp")) < 8 || len(mp4Box(data, "mdat")) == 0 {
		return 0
	}
	moov := mp4Box(data, "moov")
	desc := mp4Box(moov, "trak", "mdia", "minf", "stbl", "stsd")
	if len(desc) < 8 || len(mp4Box(desc[8:], "mp4a")) < 28 {
		return 0
	}
	header := mp4Box(moov, "mvhd")
	if len(header) < 20 {
		return 0
	}
	var scale, duration uint64
	switch header[0] {
	case 0:
		scale = uint64(binary.BigEndian.Uint32(header[12:]))
		duration = uint64(binary.BigEndian.Uint32(header[16:]))
	case 1:
		if len(header) < 32 {
			return 0
		}
		scale = uint64(binary.BigEndian.Uint32(header[20:]))
		duration = binary.BigEndian.Uint64(header[24:])
	default:
		return 0
	}
	if scale == 0 || duration > 90*scale {
		return 0
	}
	return uint32((duration + scale - 1) / scale)
}
