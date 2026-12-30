package main

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types/events"
)

func TestDeliveryWhileViewIsBeingRead(t *testing.T) {
	var d deliveryStats
	event := &events.Message{}
	d.committed(event, time.Now(), 0)
	seq := d.sequence()
	for range 50 {
		d.committed(event, time.Now(), 0)
	}
	d.refreshed(seq, time.Now(), true, true)
	if !d.pending() {
		t.Fatal("lost updates during read")
	}
	d.refreshed(d.sequence(), time.Now(), false, false)
	if d.pending() {
		t.Fatal("unchanged view kept requesting refresh")
	}
}
