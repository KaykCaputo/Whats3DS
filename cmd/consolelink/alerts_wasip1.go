//go:build wasip1

package main

import (
	"context"
	"database/sql"
	"fmt"
	"hash/maphash"
	"sync/atomic"
	"time"
	"unsafe"

	"go.mau.fi/whatsmeow"

	"whats3ds/internal/inbox"
)

//go:wasmimport ctr lidclosed
func lidClosed() uint32

//go:wasmimport ctr notify
func notify(name *byte, n, chat uint32)

var consoleClosed atomic.Bool

func socketPoll() time.Duration {
	if consoleClosed.Load() {
		return 60 * time.Millisecond
	}
	return 10 * time.Millisecond
}

func alertClosed(ctx context.Context, db *sql.DB, c *whatsmeow.Client) func(jid string) {
	seed := maphash.MakeSeed()
	return func(jid string) {
		if !consoleClosed.Load() || c.Store.ID == nil {
			return
		}
		s := inbox.Store{DB: db, Account: c.Store.ID.String()}
		name, err := s.AlertName(ctx, jid, time.Now().Unix())
		if err != nil {
			fmt.Printf("Message alert: %T\n", err)
			return
		}
		if name != "" {
			notify(unsafe.StringData(name), uint32(len(name)), uint32(maphash.String(seed, jid)))
		}
	}
}
