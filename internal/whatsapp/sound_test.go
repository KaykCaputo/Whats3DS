package whatsapp

import (
	"bytes"
	"os"
	"testing"
)

func TestSoundSeconds(t *testing.T) {
	// 1.25 seconds of mono AAC silence at 16 kHz.
	data, err := os.ReadFile("testdata/silence.m4a")
	if err != nil {
		t.Fatal(err)
	}
	if got := SoundSeconds(data); got != 2 {
		t.Fatalf("duration = %d, want 2", got)
	}
	for _, test := range []struct {
		name string
		data []byte
	}{
		{"truncated", data[:len(data)-1]},
		{"oversize", append(bytes.Clone(data), make([]byte, voiceMax)...)},
		{"wrong codec", bytes.Replace(data, []byte("mp4a"), []byte("avc1"), 1)},
		{"no samples", bytes.Replace(data, []byte("mdat"), []byte("free"), 1)},
		{"bad box length", []byte("\xff\xff\xff\xffftyp")},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SoundSeconds(test.data); got != 0 {
				t.Errorf("accepted invalid recording with duration %d", got)
			}
		})
	}
}
