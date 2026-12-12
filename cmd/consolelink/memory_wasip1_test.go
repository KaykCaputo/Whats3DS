//go:build wasip1

package main

import "testing"

func TestGuestMemoryTargetKeepsHeadroom(t *testing.T) {
	for _, reserved := range []uint32{360, 384, 424, 576, 640} {
		const initial = 233
		limit, gc := guestMemoryTarget(initial, reserved)
		capacity := int64(reserved-initial) << 16
		if capacity-limit < 2<<20 {
			t.Errorf("%d reserved pages left %d bytes of headroom", reserved, capacity-limit)
		}
		if gc <= 0 || limit <= 0 {
			t.Errorf("%d reserved pages gave invalid settings: limit=%d gc=%d", reserved, limit, gc)
		}
	}
	limit, _ := guestMemoryTarget(233, 360)
	if want := (127 << 16) - (2 << 20); limit != int64(want) {
		t.Fatalf("Old 3DS soft limit = %d, want %d", limit, want)
	}
}
