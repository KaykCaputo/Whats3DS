//go:build wasip1

package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mau.fi/whatsmeow"

	"whats3ds/internal/inbox"
	"whats3ds/internal/whatsapp"
)

const groupNamesInterval = 30 * time.Second

type groupNames struct {
	retry  map[string]time.Time
	paused time.Time
}

func (g *groupNames) next(groups []string, now time.Time) []string {
	if now.Before(g.paused) {
		return nil
	}
	var due []string
	for _, jid := range groups {
		if !now.Before(g.retry[jid]) {
			due = append(due, jid)
		}
	}
	return due
}

func (g *groupNames) failed(jid string, err error, now time.Time) bool {
	switch {
	case errors.Is(err, whatsapp.ErrNoGroupName):
		g.retry[jid] = now.Add(24 * time.Hour)
		return false
	case errors.Is(err, whatsmeow.ErrIQRateOverLimit):
		g.paused = now.Add(10 * time.Minute)
		return true
	default:
		g.retry[jid] = now.Add(time.Minute)
		return errors.Is(err, whatsmeow.ErrNotConnected) || errors.Is(err, whatsmeow.ErrIQDisconnected)
	}
}

func (g *groupNames) run(ctx context.Context, c *whatsmeow.Client, s inbox.Store, feed *historyFeed, wake <-chan struct{}) {
	g.retry = make(map[string]time.Time)
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
		groups, err := s.UnnamedGroups(ctx)
		if err != nil {
			if ctx.Err() == nil {
				fmt.Printf("Find unnamed groups: %T\n", err)
			}
			continue
		}
		var named, missing int
		for _, jid := range g.next(groups, time.Now()) {
			if ctx.Err() != nil || consoleClosed.Load() || !c.IsLoggedIn() {
				break
			}
			var result error
			refresh := func(work context.Context) error {
				result = whatsapp.RefreshGroupName(work, c, s, jid)
				return nil
			}
			if err := feed.withTurn(ctx, 10*time.Second, refresh, refresh); err != nil {
				result = err
			}
			if result == nil {
				named++
			} else {
				missing++
				if g.failed(jid, result, time.Now()) {
					break
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
		}
		if named+missing > 0 {
			fmt.Printf("Group names: loaded=%d unavailable=%d\n", named, missing)
		}
	}
}
