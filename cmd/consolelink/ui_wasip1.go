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
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/types/events"

	"whats3ds/internal/inbox"
	"whats3ds/internal/whatsapp"
)

//go:wasmimport ctr render
func render(top *byte, tn uint32, bottom *byte, bn uint32, avatar *byte, an uint32)

//go:wasmimport ctr medialayout
func mediaLayout() uint64

//go:wasmimport ctr input
func input() uint32

//go:wasmimport ctr compose
func compose(buf *byte, n uint32) int32

const (
	up          = 1
	down        = 2
	left        = 4
	right       = 8
	send        = 16
	exit        = 32
	prev        = 64
	next        = 128
	refresh     = 256
	earlierText = 0x400000
	laterText   = 0x800000
)

var bahiaTime = time.FixedZone("BRT", -3*60*60)

func chatTime(stamp int64) string {
	return time.Unix(stamp, 0).In(bahiaTime).Format("15:04")
}

func workspace(parent context.Context, c *whatsmeow.Client, h *http.Client, s inbox.Store, once *whatsapp.OncePhotos, feed *historyFeed, reports chan error) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	started := time.Now()
	var firstChat, firstPreview bool
	var missedHeartbeat atomic.Bool
	healthHandler := c.AddEventHandler(func(event any) {
		switch event.(type) {
		case *events.KeepAliveTimeout:
			missedHeartbeat.Store(true)
		case *events.Connected, *events.Disconnected, *events.KeepAliveRestored:
			missedHeartbeat.Store(false)
		}
	})
	defer c.RemoveEventHandler(healthHandler)
	jobs := make(chan string, 1)
	type mediaJob struct {
		key      inbox.MediaKey
		ctx      context.Context
		embedded bool
	}
	mediaJobs := make(chan mediaJob, 1)
	type mediaResult struct {
		key          inbox.MediaKey
		embeddedMiss bool
	}
	mediaDone := make(chan mediaResult, 1)
	mediaStopped := make(chan struct{})
	viewerJobs := make(chan viewerRequest, 1)
	lowMemory := membudget() < 512
	viewerDone := make(chan viewerResult, 1)
	var viewer photoViewer
	var imageTarget inbox.MediaKey
	type onceResult struct {
		chat, id string
		preview  []byte
		err      error
	}
	onceJobs := make(chan [2]string, 1)
	onceDone := make(chan onceResult, 1)
	syncNow := make(chan bool, 1)
	pinSyncDone := make(chan bool, 1)
	historyRequests := make(chan string, 1)
	historySent := make(chan historyRequest, 1)
	historyStopped := make(chan struct{})
	repairNow := make(chan struct{}, 1)
	repairDone := make(chan bool, 1)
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
				case repairDone <- (err == nil):
				default:
				}
			case manual := <-syncNow:
				work, stop := context.WithTimeout(ctx, 25*time.Second)
				err := func() error {
					pins, _ := s.PinsSynced(work)
					contacts, _ := s.ContactsSynced(work)
					var pinErr, contactErr error
					if manual || !pins {

						pinErr = c.FetchAppState(work, appstate.WAPatchRegularLow, manual, !manual)

						if pinErr == nil {
							pinErr = s.MarkPinsSynced(work)
						}
					}
					if manual || !contacts {

						contactErr = c.FetchAppState(work, appstate.WAPatchCriticalUnblockLow, manual, !manual)

						if contactErr == nil {
							contactErr = s.MarkContactsSynced(work)
						}
					}
					return errors.Join(pinErr, contactErr)
				}()
				stop()
				pinSyncDone <- err == nil
				if err != nil && manual {
					select {
					case reports <- errors.New("Could not refresh contacts or pins"):
					default:
					}
				}
			case request := <-onceJobs:
				work, stop := context.WithTimeout(ctx, 20*time.Second)
				var preview []byte
				err := feed.withBudget(work, 20*time.Second, func(work context.Context) error {
					var err error
					preview, err = once.Open(work, c, s, request[1])
					return err
				})
				stop()
				select {
				case onceDone <- onceResult{request[0], request[1], preview, err}:
				case <-ctx.Done():
					return
				}
			case request := <-viewerJobs:
				var image inbox.ViewerImage
				err := feed.withBudget(request.ctx, 75*time.Second, func(work context.Context) error {
					var err error
					image, err = whatsapp.OpenPhoto(work, c, s, request.key, lowMemory, decodeOriginalPhoto)
					return err
				})
				select {
				case viewerDone <- viewerResult{request.ctx, image, err}:
				case <-ctx.Done():
					clear(image.Pixels)
					return
				}
			case jid := <-jobs:
				err := feed.withBudget(ctx, 25*time.Second, func(work context.Context) error {
					return whatsapp.RefreshAvatar(work, c, h, s, jid)
				})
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
		defer close(mediaStopped)
		// One decoder owns this buffer. The renderer has three separate
		// fixed preview slots for the visible part of the conversation.
		pixels := make([]byte, inbox.PreviewBytes)
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-mediaJobs:
				result := mediaResult{key: job.key}
				var err error
				if job.embedded {
					var ready bool
					ready, err = whatsapp.RefreshEmbeddedPreview(job.ctx, s, job.key, pixels)
					result.embeddedMiss = err == nil && !ready
				} else {
					err = feed.withPreviewTurn(job.ctx,
						func(work context.Context) error {
							return whatsapp.RefreshCompactMedia(work, c, s, job.key, pixels)
						},
						func(work context.Context) error {
							return whatsapp.RefreshMedia(work, c, s, job.key, pixels)
						})
				}
				clear(pixels)
				if err != nil && !errors.Is(err, context.Canceled) {
					select {
					case reports <- fmt.Errorf("media preview: %w", err):
					default:
					}
				}
				select {
				case mediaDone <- result:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	go func() {
		defer close(historyStopped)
		for {
			select {
			case <-ctx.Done():
				return
			case jid := <-historyRequests:
				work, stop := context.WithTimeout(ctx, 15*time.Second)
				result := requestHistory(work, c, s, jid)
				stop()
				select {
				case historySent <- result:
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

	recovery := make(chan error, 1)
	go func() { recovery <- whatsapp.RecoverLocalHistory(ctx, s, c.Store.ID.ToNonAD()) }()
	recovering := true
	defer func() {
		cancel()
		<-done
		<-mediaStopped
		<-historyStopped
		viewer.close()
		select {
		case result := <-viewerDone:
			clear(result.image.Pixels)
		default:
		}
		<-sendDone
		if recovering {
			<-recovery
		}
	}()
	var chats []inbox.Chat
	var search, selected, status, draft, draftChat, sentDraft, sentChat string
	var offset, older, filter int
	var activeChat inbox.Chat
	forceDraw := false
	var nextRead, maintenanceAt, backgroundAt, reconcileAt, nextPerf, lastInput time.Time
	var update updateAsset
	var updateStatus string
	var checkingUpdate, downloadingUpdate bool
	var nextUpdateCheck time.Time
	updateResults := make(chan updateAsset, 1)
	updateDone := make(chan error, 1)
	mode := updateMode()
	updateFilename := "whats3ds.3dsx"
	if mode == 2 {
		updateFilename = "whats3ds.cia"
	}
	var readVersion, chatVersion, reconciledVersion uint64
	var chatOffset, chatFilter int
	var chatSearch string
	var haveChats, haveView, reconciled bool
	viewDirty := true
	var repairPending, pinSyncPending bool
	pinsSynced, _ := s.PinsSynced(ctx)
	contactsSynced, _ := s.ContactsSynced(ctx)
	pinsSynced = pinsSynced && contactsSynced
	var historyStatus string
	var pinRetryAt time.Time
	var maxView time.Duration
	var views int
	var lastLoop time.Time
	var maxLoop time.Duration
	samples := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}, {Name: "/gc/heap/live:bytes"}, {Name: "/memory/classes/total:bytes"}}
	var avatarPending, mediaPending bool
	var mediaEmbedded bool
	var pictureToLoad inbox.MediaKey
	embeddedMisses := make(map[inbox.MediaKey]struct{}, inbox.ViewMessages)
	var previewRetryAt time.Time
	var cancelMedia context.CancelFunc
	var visibleMask, layoutRevision, checkedRevision uint32
	var layoutChat string
	var layoutIDs [inbox.ViewMessages]string
	var textChat, textMessage string
	var textCursor uint32
	var textPart, wantedPart int
	var textFromEnd bool
	avatarRetry := make(map[string]time.Time)
	var lastPacket, lastPhotos []byte
	photos := make([]byte, inbox.ViewPhotoSize)
	pending := false
	var unlinkResult chan error
	var onceTarget, onceChat string
	var oncePreview []byte
	var onceUntil time.Time
	var oncePending bool
	composing := false
	wasOnline, wasImporting, wasStale := false, false, false
	for ctx.Err() == nil {
		key := input()
		ack := key != 0 && key != 512
		forceDraw = forceDraw || ack
		if key&exit != 0 {
			return nil
		}
		now := time.Now()
		if mode != 0 && !checkingUpdate && update.Name == "" && !now.Before(nextUpdateCheck) {
			checkingUpdate = true
			updateStatus = "Checking for updates..."
			viewDirty = true
			go func() {
				work, stop := context.WithTimeout(ctx, 20*time.Second)
				defer stop()
				result, err := checkUpdate(work, h, updateFilename)
				if err != nil {
					result.Digest = "unavailable"
				}
				updateResults <- result
			}()
		}
		select {
		case result := <-updateResults:
			update = result
			checkingUpdate = false
			nextUpdateCheck = now.Add(30 * time.Minute)
			switch {
			case result.Digest == "unavailable":
				updateStatus = "Could not check for updates"
			case result.Name != "":
				updateStatus = "Update available"
			default:
				updateStatus = "You're up to date"
			}
			viewDirty = true
		case err := <-updateDone:
			downloadingUpdate = false
			if err == nil {
				return nil
			}
			updateStatus = "Download failed. Try again."
			viewDirty = true
		default:
		}
		if key&0x200000 != 0 && update.Name != "" && !downloadingUpdate {
			downloadingUpdate = true
			updateStatus = "Downloading update..."
			viewDirty = true
			go func(asset updateAsset) {
				work, stop := context.WithTimeout(ctx, 10*time.Minute)
				defer stop()
				updateDone <- downloadUpdate(work, h, asset)
			}(update)
		}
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
		if unlinkResult == nil && (c.Store.ID == nil || c.Store.Deleted) {
			return errors.New("Device unlinked; restart to pair again")
		}
		online := c.IsConnected() && c.IsLoggedIn()
		stale := online && missedHeartbeat.Load()
		if wasStale != stale {
			wasStale, viewDirty = stale, true
		}
		if online != wasOnline {
			viewDirty = true
			if online {
				feed.exhausted, feed.retryDelay = false, 0
				backgroundAt = now.Add(30 * time.Second)
				reconcileAt = backgroundAt
				maintenanceAt = backgroundAt
				reconciled = false
			}
		}
		wasOnline = online
		importing := feed.importing.Load()
		if importing != wasImporting {
			viewDirty = true
			wasImporting = importing
		}
		select {
		case err := <-recovery:
			recovering = false
			if err != nil {
				status = "Could not restore saved history"
			}
			viewDirty = true
		default:
		}
		select {
		case repaired := <-repairDone:
			repairPending = false
			reconciled = repaired
			if selected != "" {
				if canonical, err := inbox.Canonical(ctx, s.DB, selected); err == nil && selected != canonical {
					selected = canonical
					viewDirty = true
				}
			}
		case synced := <-pinSyncDone:
			pinSyncPending = false
			pinsSynced = pinsSynced || synced
			pinRetryAt = now.Add(5 * time.Minute)
			if status == "Refreshing contacts and pins..." {
				status = ""
			}
			viewDirty = true
		case result := <-mediaDone:
			if cancelMedia != nil {
				cancelMedia()
				cancelMedia = nil
			}
			mediaPending = false
			if result.embeddedMiss && result.key.JID == selected && slices.Contains(layoutIDs[:], result.key.ID) {
				embeddedMisses[result.key] = struct{}{}
			}
			viewDirty = true
		case jid := <-avatarDone:
			avatarPending = false
			if len(avatarRetry) >= 128 {
				clear(avatarRetry)
			}
			avatarRetry[jid] = now.Add(2 * time.Minute)
			viewDirty = true
		default:
		}
		select {
		case err := <-reports:
			// Background media failures must not overwrite connection/send status.
			if !strings.HasPrefix(err.Error(), "profile photo:") && !strings.HasPrefix(err.Error(), "media preview:") {
				status = err.Error()
			}
			viewDirty = true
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
			viewDirty = true
		default:
		}
		if key&0x40000 != 0 && unlinkResult == nil {
			unlinkResult = make(chan error, 1)
			go func(result chan<- error) {
				work, stop := context.WithTimeout(ctx, 30*time.Second)
				defer stop()
				result <- c.Logout(work)
			}(unlinkResult)
			status = "Unlinking device..."
			viewDirty = true
		}
		select {
		case err := <-unlinkResult:
			unlinkResult = nil
			if err == nil {
				relink()
				return nil
			}
			status = "Could not unlink. Try again while online."
			viewDirty = true
		default:
		}
		if key&0x80000 != 0 {
			if viewer.ctx != nil {
				viewer.close()
			} else if oncePreview != nil {
				clear(oncePreview)
				oncePreview = nil
			} else if onceTarget != "" && online && !oncePending {
				onceJobs <- [2]string{selected, onceTarget}
				oncePending = true
			} else if imageTarget.ID != "" {
				preview, _ := s.CachedPreview(ctx, imageTarget)
				viewer.open(ctx, imageTarget, preview)
				if cancelMedia != nil {
					cancelMedia()
				}
			}
			viewDirty = true
		}
		if viewer.ctx != nil && !viewer.finished && viewer.ctx.Err() != nil {
			viewer.receive(viewerResult{ctx: viewer.ctx, err: viewer.ctx.Err()})
			viewDirty = true
		}
		if viewer.ctx != nil && !viewer.finished && !viewer.queued {
			select {
			case viewerJobs <- viewerRequest{viewer.ctx, viewer.target}:
				viewer.queued = true
				viewDirty = true
			default:
			}
		}
		select {
		case result := <-viewerDone:
			viewer.receive(result)
			viewDirty = true
		default:
		}
		select {
		case result := <-onceDone:
			oncePending = false
			if result.err == nil && selected == result.chat {
				oncePreview, onceChat = result.preview, result.chat
				onceUntil = now.Add(15 * time.Second)
			} else {
				clear(result.preview)
				status = "View-once photo unavailable"
			}
			viewDirty = true
		default:
		}
		if key&0x4000 != 0 {
			composing = false
			buf := make([]byte, 121)
			n := compose(unsafe.SliceData(buf), uint32(len(buf)))
			if n >= 0 && n < int32(len(buf)) {
				search = strings.TrimSpace(string(buf[:n]))
				offset = 0
				filter = 0
			}
			viewDirty = true
		}
		if key&0x8000 != 0 {
			composing = false
		}
		if key&0x20000 != 0 {
			filter = int(key & 0xff)
			offset = 0
			key = 0
			viewDirty = true
		}
		if key&0x10000 != 0 {
			row := int(key & 0xff)
			if row < len(chats) {
				activeChat = chats[row]
				selected = activeChat.JID
				older = 0
				wantedPart = 0
			}
			key = 0
			viewDirty = true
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
		previousOffset := older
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
		if older != previousOffset {
			wantedPart = -1
			if key&down != 0 {
				wantedPart = 0
			}
		}
		if key == earlierText {
			wantedPart = max(0, textPart-1)
		} else if key == laterText {
			wantedPart = textPart + 1
		}
		if key&refresh != 0 {
			if online && !pinSyncPending {
				syncNow <- true
				pinSyncPending = true
			}
			clear(avatarRetry)
			if err := s.RetryMissingAvatars(ctx); err != nil {
				status = "Photo refresh failed"
			}
			reconcileAt = time.Time{}
			if pinSyncPending {
				status = "Refreshing contacts and pins..."
			}
			if selected != "" {
				if err := s.RetryMedia(ctx, selected); err != nil {
					status = "Photo refresh failed"
				}
			}
		}
		if key&512 != 0 {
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
		if oncePreview != nil && (onceChat != selected || now.After(onceUntil)) {
			clear(oncePreview)
			oncePreview = nil
			viewDirty = true
		}
		backgroundReady := online && viewer.ctx == nil && !recovering && !composing && !pending && now.After(backgroundAt) && now.Sub(lastInput) >= 2*time.Second
		idle := backgroundReady && !importing
		// Refresh after visible data commits. Protocol-only writes can arrive
		// continuously during sync without changing the inbox.
		version := inboxRevision()
		if backgroundReady && !pinsSynced && !pinSyncPending && !repairPending && !avatarPending && !mediaPending && !now.Before(pinRetryAt) {
			syncNow <- false
			pinSyncPending = true
		}
		if idle && !pinSyncPending && !repairPending && !avatarPending && !mediaPending && now.After(reconcileAt) &&
			(!reconciled || reconciledVersion != version) {
			select {
			case repairNow <- struct{}{}:
				repairPending = true
				reconciled, reconciledVersion = true, version
				reconcileAt = now.Add(10 * time.Second)
			default:
			}
		}
		manualHistory := key&0x100000 != 0
		allowedHistory := online && viewer.ctx == nil && !recovering && !composing && !pending &&
			!oncePending && (manualHistory || now.Sub(lastInput) >= time.Second)
		if allowedHistory || manualHistory || feed.waiting {
			newStatus := feed.step(ctx, s, now, selected, allowedHistory, manualHistory, historyRequests, historySent)
			if newStatus != historyStatus {
				historyStatus = newStatus
				viewDirty = true
			}
		}
		if report := mediaLayout(); uint32(report>>32) == layoutRevision && checkedRevision != layoutRevision {
			checkedRevision = layoutRevision
			mask := uint32(report)
			viewDirty = viewDirty || visibleMask != mask
			visibleMask = mask
			if cancelMedia != nil {
				visible := false
				for i, id := range layoutIDs {
					visible = visible || (visibleMask&(1<<i) != 0 && id == pictureToLoad.ID)
				}
				if !visible {
					cancelMedia()
				}
			}
		}
		maintenanceDue := idle && !repairPending && !avatarPending && !mediaPending && !now.Before(maintenanceAt)
		mediaRetryDue := !previewRetryAt.IsZero() && !now.Before(previewRetryAt) && online && viewer.ctx == nil && !recovering && !pending && !pinSyncPending && !repairPending && !mediaPending && !avatarPending && !oncePending
		dbChanged := readVersion != version && !now.Before(nextRead)
		if !composing && (!haveView || viewDirty || forceDraw || key != 0 || dbChanged || maintenanceDue || mediaRetryDue) {
			viewStarted := time.Now()
			if !haveChats || chatVersion != version || chatOffset != offset || chatFilter != filter || chatSearch != search {
				var err error
				chats, err = s.Chats(ctx, offset, filter, search)
				if errors.Is(err, errSQLiteMemory) {
					viewDirty = true
					time.Sleep(250 * time.Millisecond)
					continue
				}
				if err != nil {
					return fmt.Errorf("load conversations: %w", err)
				}
				haveChats = true
				chatVersion, chatOffset, chatFilter, chatSearch = version, offset, filter, search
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

			view := inbox.View{Version: appVersion, UpdateStatus: updateStatus, CanUpdate: update.Name != "" && !downloadingUpdate, Selected: -1, Filter: filter, Online: online, Status: status}
			clear(photos)
			if view.Status == "" && recovering {
				view.Status = "Restoring saved conversations..."
			}
			if view.Status == "" {
				view.Status = historyStatus
			}
			if view.Status == "" {
				if stale {
					view.Status = "Waiting for network..."
				} else if online && importing {
					view.Status = "Syncing conversations..."
				} else if online && len(chats) == 0 {
					view.Status = "Waiting for conversations..."
				} else if online {
					view.Status = "Connected"
				} else {
					view.Status = "Reconnecting..."
				}
			}
			var avatarTarget string
			var scopeIDs [inbox.ViewMessages]string
			var pictureCandidate inbox.MediaKey
			var pictureKind int
			var pictureEmbedded bool
			var visiblePreviews int
			previewRetryAt = time.Time{}
			imageTarget = inbox.MediaKey{}
			scopeChanged := layoutChat != selected
			for row, ch := range chats {
				stamp := ""
				if ch.Stamp > 0 {
					stamp = chatTime(ch.Stamp)
				}
				view.Chats = append(view.Chats, inbox.ViewChat{Name: ch.Name, Preview: ch.Preview, Stamp: stamp, Unread: ch.Unread, Group: strings.HasSuffix(ch.JID, "@g.us"), Pinned: ch.Pinned})
				if photo, checked, err := s.Avatar(ctx, ch.JID); err == nil {
					inbox.PutViewAvatar(photos, row, photo)
					if avatarTarget == "" && now.After(avatarRetry[ch.JID]) && now.Unix()-checked >= 3600 {
						avatarTarget = ch.JID
					}
				}
			}
			if selected != "" {
				view.Selected = visible
				ch := activeChat
				view.ActiveName = ch.Name
				view.ActiveGroup = strings.HasSuffix(selected, "@g.us")
				if visible >= 0 {
					stride := inbox.AvatarStride
					copy(photos[inbox.ActiveAvatarOffset:], photos[visible*stride:(visible+1)*stride])
				} else if photo, _, err := s.Avatar(ctx, selected); err == nil {
					inbox.PutViewAvatar(photos, inbox.ViewRows+inbox.ViewMessages, photo)
				}
				// Keep the unread-filtered row visible while browsing it.
				if visible >= 0 && ch.Unread > 0 && filter != 1 {
					if err := s.Read(ctx, selected); err != nil && !errors.Is(err, errSQLiteMemory) {
						return fmt.Errorf("mark conversation read: %w", err)
					}
				}
				msgs, err := s.Messages(ctx, selected, older)
				if errors.Is(err, errSQLiteMemory) {
					viewDirty = true
					time.Sleep(250 * time.Millisecond)
					continue
				}
				if err != nil {
					return fmt.Errorf("load messages: %w", err)
				}
				if len(msgs) == 0 && older > 0 {
					older = max(0, older-inbox.ViewMessages)
					continue
				}
				var activeBody string
				if len(msgs) > 0 {
					anchor := msgs[0]
					lastPart := max(0, anchor.BodyRunes-1) / inbox.ViewBodyRunes
					newMessage := selected != textChat || anchor.ID != textMessage
					if newMessage && key&(up|down|left|right|0x10000) == 0 && older == 0 {
						wantedPart = 0
					}
					part := wantedPart
					if part < 0 {
						part = lastPart
					}
					part = min(part, lastPart)
					activeBody, err = s.MessageText(ctx, anchor, part)
					if errors.Is(err, errSQLiteMemory) {
						viewDirty = true
						time.Sleep(250 * time.Millisecond)
						continue
					}
					if err != nil {
						return fmt.Errorf("load message text: %w", err)
					}
					if newMessage || part != textPart {
						textFromEnd = wantedPart < 0 || (key == earlierText) ||
							(!newMessage && part < textPart)
						textCursor++
					}
					textChat, textMessage, textPart = selected, anchor.ID, part
					wantedPart = part
					view.TextCursor, view.TextFromEnd = textCursor, textFromEnd
					view.TextEarlier, view.TextLater = part > 0, part < lastPart
				} else if textMessage != "" {
					textMessage = ""
					textCursor++
				}
				onceTarget = ""
				if !oncePending && oncePreview == nil {
					for _, m := range msgs {
						if m.Body == whatsapp.ViewOncePhoto && once.Available(m.ID) {
							onceTarget = m.ID
							break
						}
					}
				}
				for i, message := range msgs {
					scopeIDs[len(msgs)-1-i] = message.ID
				}
				scopeChanged = scopeChanged || scopeIDs != layoutIDs
				if scopeChanged {
					clear(embeddedMisses)
					visibleMask = 0
					if cancelMedia != nil && (layoutChat != selected || !slices.Contains(scopeIDs[:], pictureToLoad.ID)) {
						cancelMedia()
					}
				}
				slot := uint8(0)
				for i := len(msgs) - 1; i >= 0; i-- {
					m := msgs[i]
					body := m.Body
					if i == 0 {
						body = activeBody
					}
					if m.ID == onceTarget {
						body = "View-once photo   (Y to open)"
					}
					index := len(view.Messages)
					entry := inbox.ViewMessage{Body: body, Stamp: chatTime(m.Stamp), Mine: m.Outgoing, Receipt: m.Receipt}
					if view.ActiveGroup && !m.Outgoing {
						entry.Sender = m.Sender
					}
					if m.HasMedia {
						entry.MediaKind = uint8(m.Media.Kind)
					} else if strings.HasPrefix(m.Body, "[Image]") {
						entry.MediaKind = 1
					} else if strings.HasPrefix(m.Body, "[Sticker]") {
						entry.MediaKind = 2
					}
					if i == 0 && view.TextEarlier {
						entry.MediaKind = 0
					}
					if visibleMask&(1<<index) != 0 && entry.MediaKind == 1 {
						imageTarget = inbox.MediaKey{JID: selected, ID: m.ID}
					}
					if viewer.ctx == nil && oncePreview == nil && slot < inbox.ViewMediaSlots && visibleMask&(1<<index) != 0 && m.HasMedia {
						mediaKey := inbox.MediaKey{JID: selected, ID: m.ID}
						if m.HasPreview {
							if preview, err := s.CachedPreview(ctx, mediaKey); err == nil && len(preview) > 0 {
								inbox.PutViewMedia(photos, int(slot), preview)
								slot++
								visiblePreviews++
								entry.PreviewSlot = slot
							}
						} else {
							_, triedEmbedded := embeddedMisses[mediaKey]
							local := m.HasEmbedded && !triedEmbedded
							if local || online && m.Media.PreviewDue(now.Unix()) {
								if pictureCandidate.ID == "" || local && !pictureEmbedded ||
									local == pictureEmbedded && pictureKind != 2 && m.Media.Kind == 2 {
									pictureCandidate, pictureKind, pictureEmbedded = mediaKey, m.Media.Kind, local
								}
							} else if online && m.Media.Checked < 0 {
								due := time.Unix(-m.Media.Checked, 0)
								if previewRetryAt.IsZero() || due.Before(previewRetryAt) {
									previewRetryAt = due
								}
							}
						}
					}
					view.Messages = append(view.Messages, entry)
				}
				if draftChat == selected {
					view.Draft = draft
				}
			}
			if pictureEmbedded && mediaPending && !mediaEmbedded && cancelMedia != nil {
				cancelMedia()
			}
			if pictureCandidate.ID != "" && !mediaPending && !oncePending && viewer.ctx == nil {
				var jobContext context.Context
				jobContext, cancelMedia = context.WithCancel(ctx)
				mediaJobs <- mediaJob{key: pictureCandidate, ctx: jobContext, embedded: pictureEmbedded}
				mediaPending = true
				mediaEmbedded = pictureEmbedded
				pictureToLoad = pictureCandidate
			}
			if backgroundReady && pictureCandidate.ID == "" && !pinSyncPending && !repairPending && !mediaPending && !avatarPending && avatarTarget != "" {
				jobs <- avatarTarget
				avatarPending = true
			}
			if oncePending {
				view.Status = "Opening view-once photo..."
			} else if onceTarget != "" && status == "" {
				view.Status = "Y: Open view-once photo"
			} else if imageTarget.ID != "" && status == "" {
				view.Status = "Y: Open photo"
			}
			if viewer.ctx != nil {
				view.ViewerOpen = true
				view.Status = viewer.status
			}
			if oncePreview != nil {
				if cancelMedia != nil {
					cancelMedia()
				}
				clear(photos[inbox.ViewAvatarSize:inbox.ActiveAvatarOffset])
				view.ViewOnceOpen = true
				inbox.PutViewMedia(photos, 0, oncePreview)
			}

			packet := view.Encode()
			if scopeChanged || forceDraw || !bytes.Equal(packet, lastPacket) || !bytes.Equal(photos, lastPhotos) {
				layoutChat, layoutIDs = selected, scopeIDs
				layoutRevision++
				render(unsafe.SliceData(packet), uint32(len(packet)), nil, layoutRevision, unsafe.SliceData(photos), uint32(len(photos)))
				if !firstChat && view.ActiveName != "" {
					firstChat = true
					fmt.Printf("First chat submitted to renderer: ms=%d\n", time.Since(started).Milliseconds())
				}
				if !firstPreview && visiblePreviews > 0 {
					firstPreview = true
					fmt.Printf("First media preview submitted to renderer: ms=%d\n", time.Since(started).Milliseconds())
				}
				if lastPhotos == nil {
					lastPhotos = make([]byte, inbox.ViewPhotoSize)
				}
				lastPacket = packet
				lastPhotos, photos = photos, lastPhotos
				clear(photos)
				forceDraw = false
			}
			elapsed := time.Since(viewStarted)
			if elapsed > maxView {
				maxView = elapsed
			}
			views++
			haveView, viewDirty, readVersion = true, false, version
			nextRead = time.Now().Add(500 * time.Millisecond)
			if idle && !repairPending {
				maintenanceAt = now.Add(30 * time.Second)
			}
		}
		time.Sleep(16 * time.Millisecond)
	}
	return ctx.Err()
}
