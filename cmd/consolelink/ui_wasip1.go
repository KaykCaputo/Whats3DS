//go:build wasip1

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime/metrics"
	"strings"
	"time"
	"unsafe"

	"go.mau.fi/whatsmeow"

	"whats3ds/internal/inbox"
	"whats3ds/internal/whatsapp"
)

//go:wasmimport ctr render
func render(top *byte, tn uint32, bottom *byte, bn uint32, avatar *byte, an uint32)

//go:wasmimport ctr input
func input() uint32

//go:wasmimport ctr compose
func compose(buf *byte, n uint32) int32

const (
	up      = 1
	down    = 2
	left    = 4
	right   = 8
	send    = 16
	exit    = 32
	prev    = 64
	next    = 128
	refresh = 256
)

func workspace(parent context.Context, c *whatsmeow.Client, h *http.Client, s inbox.Store, reports chan error) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	jobs := make(chan string, 1)
	mediaJobs := make(chan inbox.MediaKey, 1)
	mediaDone := make(chan struct{}, 1)
	syncNow := make(chan struct{}, 1)
	repairNow := make(chan struct{}, 1)
	repairDone := make(chan struct{}, 1)
	done := make(chan struct{})
	sendDone := make(chan struct{})
	avatarDone := make(chan string, 1)
	sendJobs := make(chan [2]string, 1)
	sent := make(chan error, 1)
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-repairNow:
				work, stop := context.WithTimeout(ctx, 10*time.Second)
				err := s.Reconcile(work)
				stop()
				if err != nil && ctx.Err() == nil {
					select {
					case reports <- fmt.Errorf("contact merge: %w", err):
					default:
					}
				}
				select {
				case repairDone <- struct{}{}:
				default:
				}
			case <-syncNow:
				work, stop := context.WithTimeout(ctx, 45*time.Second)
				err := whatsapp.SyncContacts(work, c, s)
				// Group names arrive through history/contact events; avoid a
				// potentially huge GetJoinedGroups response on a constrained heap.
				stop()
				if err != nil {
					select {
					case reports <- err:
					default:
					}
				}
			case key := <-mediaJobs:
				work, stop := context.WithTimeout(ctx, 25*time.Second)
				err := whatsapp.RefreshMedia(work, c, s, key)
				stop()
				if err != nil {
					select {
					case reports <- fmt.Errorf("media preview: %w", err):
					default:
					}
				}
				select {
				case mediaDone <- struct{}{}:
				case <-ctx.Done():
					return
				}
			case jid := <-jobs:
				work, stop := context.WithTimeout(ctx, 25*time.Second)
				err := whatsapp.RefreshAvatar(work, c, h, s, jid)
				stop()
				if err != nil {
					select {
					case reports <- fmt.Errorf("profile photo: %w", err):
					default:
					}
				}
				select {
				case avatarDone <- jid:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	go func() {
		defer close(sendDone)
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-sendJobs:
				work, stop := context.WithTimeout(ctx, 40*time.Second)
				err := whatsapp.Send(work, c, s, job[0], job[1])
				stop()
				select {
				case sent <- err:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	defer func() { cancel(); <-done; <-sendDone }()
	var chats []inbox.Chat
	var selected, status, draft, draftChat, sentDraft, sentChat string
	var offset, older, filter int
	var activeChat inbox.Chat
	forceDraw := false
	var nextDraw, backgroundAt, reconcileAt, nextPerf, lastInput time.Time
	var repairPending bool
	var maxView time.Duration
	var views int
	var lastLoop time.Time
	var maxLoop time.Duration
	samples := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}, {Name: "/gc/heap/live:bytes"}, {Name: "/memory/classes/total:bytes"}}
	var avatarPending, mediaPending bool
	avatarRetry := make(map[string]time.Time)
	var lastPacket, lastPhotos []byte
	pending := false
	composing := false
	wasOnline := false
	for ctx.Err() == nil {
		key := input()
		ack := key != 0 && key != 512
		forceDraw = forceDraw || ack
		if key&exit != 0 {
			return nil
		}
		now := time.Now()
		if !lastLoop.IsZero() && now.Sub(lastLoop) > maxLoop {
			maxLoop = now.Sub(lastLoop)
		}
		lastLoop = now
		if key != 0 {
			lastInput = now
		}
		if nextPerf.IsZero() {
			nextPerf = now.Add(10 * time.Second)
		}
		if now.After(nextPerf) {
			metrics.Read(samples)
			// Only numeric counters, never contact or message data.
			fmt.Fprintf(os.Stdout, "Perf Go: views=%d max_view_ms=%d max_loop_ms=%d gc_cycles=%d live_bytes=%d sys_bytes=%d\n", views, maxView.Milliseconds(), maxLoop.Milliseconds(), samples[0].Value.Uint64(), samples[1].Value.Uint64(), samples[2].Value.Uint64())
			nextPerf = now.Add(10 * time.Second)
			maxView = 0
			maxLoop = 0
			views = 0
		}
		if c.Store.ID == nil || c.Store.Deleted {
			return errors.New("Device unlinked; restart to pair again")
		}
		online := c.IsConnected() && c.IsLoggedIn()
		if online && !wasOnline {
			backgroundAt = now.Add(30 * time.Second)
			reconcileAt = backgroundAt
		}
		wasOnline = online
		select {
		case <-repairDone:
			repairPending = false
			if selected != "" {
				if canonical, err := inbox.Canonical(ctx, s.DB, selected); err == nil {
					selected = canonical
				}
			}
			nextDraw = time.Time{}
		case <-mediaDone:
			mediaPending = false
			nextDraw = time.Time{}
		case jid := <-avatarDone:
			avatarPending = false
			if len(avatarRetry) >= 128 {
				clear(avatarRetry)
			}
			avatarRetry[jid] = now.Add(2 * time.Minute)
			nextDraw = time.Time{}
		default:
		}
		select {
		case err := <-reports:
			// Background media failures must not overwrite connection/send status.
			if !strings.HasPrefix(err.Error(), "profile photo:") && !strings.HasPrefix(err.Error(), "media preview:") {
				status = err.Error()
			}
			nextDraw = time.Time{}
		default:
		}
		select {
		case err := <-sent:
			pending = false
			forceDraw = true
			if errors.Is(err, whatsapp.ErrLocalAfterSend) {
				status = "Sent; local save failed"
				if draft == sentDraft && draftChat == sentChat {
					draft = ""
					draftChat = ""
				}
			} else if err != nil {
				status = "Send unconfirmed; check phone"
			} else {
				status = "Sent to WhatsApp"
				if draft == sentDraft && draftChat == sentChat {
					draft = ""
					draftChat = ""
				}
			}
			nextDraw = time.Time{}
		default:
		}
		if key&0x20000 != 0 {
			filter = int(key & 0xff)
			offset = 0
			key = 0
			nextDraw = time.Time{}
		}
		if key&0x10000 != 0 {
			row := int(key & 0xff)
			if row < len(chats) {
				activeChat = chats[row]
				selected = activeChat.JID
				older = 0
			}
			key = 0
			nextDraw = time.Time{}
		}
		// Touch scroll moves a single row; L/R jumps a page. The D-pad
		// is reserved exclusively for the active conversation's history.
		if key&prev != 0 {
			offset = max(0, offset-inbox.ViewRows)
		}
		if key&next != 0 && len(chats) == inbox.ViewRows {
			offset += inbox.ViewRows
		}
		if key&4096 != 0 && len(chats) == inbox.ViewRows {
			offset++
		}
		if key&8192 != 0 {
			offset = max(0, offset-1)
		}
		if key&up != 0 {
			older++
		}
		if key&down != 0 {
			older = max(0, older-1)
		}
		if key&left != 0 {
			older += inbox.ViewMessages
		}
		if key&right != 0 {
			older = max(0, older-inbox.ViewMessages)
		}
		if key&refresh != 0 {
			select {
			case syncNow <- struct{}{}:
			default:
			}
			clear(avatarRetry)
			if err := s.RetryMissingAvatars(ctx); err != nil {
				status = "Photo refresh failed"
			}
			reconcileAt = time.Time{}
			status = "Refreshing contacts"
		}
		if key&512 != 0 && selected != "" {
			composing = true
		}
		if key&send != 0 || (key&1024 != 0 && composing) {
			composing = false
			buf := make([]byte, 121)
			n := compose(unsafe.SliceData(buf), uint32(len(buf)))
			if n >= 0 && n < int32(len(buf)) {
				draft = string(buf[:n])
				draftChat = selected
				if key&send != 0 && strings.TrimSpace(draft) != "" {
					if !online {
						status = "Not connected; draft retained"
					} else if pending {
						status = "Previous send pending"
					} else {
						sentChat, sentDraft = selected, draft
						sendJobs <- [2]string{selected, draft}
						pending = true
						status = "Sending..."
					}
				}
			}
		}
		// The list query reads protocol contact names directly. Do not copy
		// the entire address book every five minutes. X still requests a refresh.
		idle := online && !composing && !pending && now.After(backgroundAt) && now.Sub(lastInput) >= 2*time.Second
		if idle && !repairPending && !avatarPending && !mediaPending && now.After(reconcileAt) {
			select {
			case repairNow <- struct{}{}:
				repairPending = true
				reconcileAt = now.Add(10 * time.Second)
			default:
			}
		}
		if !composing && (forceDraw || key != 0 || now.After(nextDraw)) {
			viewStarted := time.Now()
			var err error
			if !composing {
				chats, err = s.Chats(ctx, offset, filter)
				if err != nil {
					return err
				}
			}
			if len(chats) == 0 && offset > 0 {
				offset--
				continue
			}
			if selected == "" && len(chats) > 0 {
				activeChat = chats[0]
				selected = activeChat.JID
				older = 0
			}
			visible := -1
			for i, ch := range chats {
				if ch.JID == selected {
					visible = i
					activeChat = ch
					break
				}
			}

			view := inbox.View{Selected: -1, Filter: filter, Online: online, Status: status}
			photos := make([]byte, inbox.ViewPhotoSize)
			if view.Status == "" {
				if online {
					view.Status = "Connected"
				} else {
					view.Status = "Reconnecting..."
				}
			}
			for row, ch := range chats {
				stamp := ""
				if ch.Stamp > 0 {
					stamp = time.Unix(ch.Stamp, 0).Format("15:04")
				}
				view.Chats = append(view.Chats, inbox.ViewChat{Name: ch.Name, Preview: ch.Preview, Stamp: stamp, Unread: ch.Unread, Group: strings.HasSuffix(ch.JID, "@g.us"), Pinned: ch.Pinned})
				if photo, checked, err := s.Avatar(ctx, ch.JID); err == nil {
					inbox.PutViewAvatar(photos, row, photo)
					if idle && !repairPending && !avatarPending && !mediaPending && now.After(avatarRetry[ch.JID]) && now.Unix()-checked >= 3600 {
						select {
						case jobs <- ch.JID:
							avatarPending = true
						default:
						}
					}
				}
			}
			if selected != "" {
				view.Selected = visible
				ch := activeChat
				view.ActiveName = ch.Name
				view.ActiveGroup = strings.HasSuffix(selected, "@g.us")
				if photo, _, err := s.Avatar(ctx, selected); err == nil {
					inbox.PutViewAvatar(photos, inbox.ViewRows+inbox.ViewMessages, photo)
				}
				// Keep the unread-filtered row visible while browsing it.
				if visible >= 0 && ch.Unread > 0 && filter != 1 {
					if err = s.Read(ctx, selected); err != nil {
						return err
					}
				}
				msgs, err := s.Messages(ctx, selected, older)
				if err != nil {
					return err
				}
				if len(msgs) == 0 && older > 0 {
					older = max(0, older-inbox.ViewMessages)
					continue
				}
				for i := len(msgs) - 1; i >= 0; i-- {
					m := msgs[i]
					view.Messages = append(view.Messages, inbox.ViewMessage{Body: m.Body, Stamp: time.Unix(m.Stamp, 0).Format("15:04"), Mine: m.Outgoing})
					if strings.HasPrefix(m.Body, "[Image]") || strings.HasPrefix(m.Body, "[Sticker]") {
						mediaKey := inbox.MediaKey{JID: selected, ID: m.ID}
						if preview, available, checked, err := s.MediaPreview(ctx, mediaKey); err == nil && available {
							inbox.PutViewAvatar(photos, inbox.ViewRows+len(view.Messages)-1, preview)
							if len(preview) == 0 && idle && !repairPending && !avatarPending && !mediaPending && now.Unix()-checked >= 3600 {
								select {
								case mediaJobs <- mediaKey:
									mediaPending = true
								default:
								}
							}
						}
					}

				}
				if draftChat == selected {
					view.Draft = draft
				}
			}
			packet := view.Encode()
			if forceDraw || !bytes.Equal(packet, lastPacket) || !bytes.Equal(photos, lastPhotos) {
				render(unsafe.SliceData(packet), uint32(len(packet)), nil, 0, unsafe.SliceData(photos), uint32(len(photos)))
				lastPacket, lastPhotos = packet, photos
				forceDraw = false
			}
			elapsed := time.Since(viewStarted)
			if elapsed > maxView {
				maxView = elapsed
			}
			views++
			nextDraw = time.Now().Add(2 * time.Second)
		}
		time.Sleep(16 * time.Millisecond)
	}
	return ctx.Err()
}
