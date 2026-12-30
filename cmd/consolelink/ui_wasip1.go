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
	scrollChats = 0x40000000
	replyAction = 0x80000000
)

// Keep the search actions in sync with native/link/view.h.
const (
	searchMessages = 0x10000000 + iota
	searchPrev
	searchNext
	searchClose
	searchHit
)

type messageResults struct {
	query  string
	offset int
	more   bool
	hits   []inbox.MessageMatch
}

type stickerPlayback struct {
	frames []inbox.StickerFrame
	slot   int
	index  int
	next   time.Time
}

func (a *stickerPlayback) advance(now time.Time) bool {
	if a.slot < 0 || now.Before(a.next) {
		return false
	}
	a.index = (a.index + 1) % len(a.frames)
	a.next = now.Add(a.frames[a.index].Delay)
	return true
}

type cachedAvatar struct {
	data    []byte
	checked int64
	used    uint64
	stale   bool
}

type messagePage struct {
	chat     string
	offset   int
	revision uint64
	rows     []inbox.Message
}

func (p *messagePage) read(ctx context.Context, load func(context.Context, string, int) ([]inbox.Message, error), chat string, offset int, revision uint64) ([]inbox.Message, error) {
	if p.chat != chat || p.offset != offset || p.revision != revision {
		rows, err := load(ctx, chat, offset)
		if err != nil {
			return nil, err
		}
		*p = messagePage{chat, offset, revision, rows}
	}
	return p.rows, nil
}

type previewSlots [inbox.ViewMediaSlots]inbox.MediaKey

func (slots previewSlots) reuse(key inbox.MediaKey, previous, photos []byte, slot int) bool {
	index := slices.Index(slots[:], key)
	if index < 0 || len(previous) != inbox.ViewPhotoSize {
		return false
	}
	from := inbox.ViewAvatarSize + index*inbox.MediaStride
	to := inbox.ViewAvatarSize + slot*inbox.MediaStride
	copy(photos[to:to+inbox.MediaStride], previous[from:from+inbox.MediaStride])
	return true
}

func chatTime(stamp int64) string {
	return time.Unix(stamp, 0).In(localZone).Format("15:04")
}

func listTime(stamp int64, now time.Time) string {
	today := time.Unix(serverNow(now), 0).In(localZone)
	at := time.Unix(stamp, 0).In(localZone)
	if at.Year() == today.Year() && at.YearDay() == today.YearDay() {
		return at.Format("15:04")
	}
	return at.Format("02/01")
}

func replyTarget(key, revision uint32, ids [inbox.ViewMessages]string) string {
	if key != replyAction|revision {
		return ""
	}
	for i := len(ids) - 1; i >= 0; i-- {
		if ids[i] != "" {
			if ids[i] == sendingID {
				return ""
			}
			return ids[i]
		}
	}
	return ""
}

type chatDrafts map[string]string

func (d chatDrafts) set(chat, text string) {
	if text == "" {
		delete(d, chat)
	} else {
		d[chat] = text
	}
}

func (d chatDrafts) move(from, to string) {
	if d[to] == "" {
		d.set(to, d[from])
	}
	delete(d, from)
}

// A receipt belongs to the submitted text, even if another chat is open now.
func (d chatDrafts) finish(chat, text string, err error) {
	if (err == nil || errors.Is(err, whatsapp.ErrLocalAfterSend)) && d[chat] == text {
		delete(d, chat)
	}
}

func workspace(parent context.Context, c *whatsmeow.Client, h, photoClient *http.Client, s inbox.Store, once *whatsapp.OncePhotos, feed *historyFeed, reports chan error, updateFilename string, initialUpdate updateCheck) error {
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
		animate  bool
	}
	mediaJobs := make(chan mediaJob, 1)
	type mediaResult struct {
		key           inbox.MediaKey
		embeddedMiss  bool
		animate       bool
		frames        []inbox.StickerFrame
		animationRead bool
	}
	mediaDone := make(chan mediaResult, 1)
	mediaStopped := make(chan struct{})
	viewerJobs := make(chan viewerRequest, 1)
	viewerStopped := make(chan struct{})
	_, reserved := guestMemoryReservation()
	lowMemory := reserved < 512
	frameLimit := inbox.MaxStickerAnimationFrames
	if lowMemory {
		frameLimit = 8
	}
	viewerDone := make(chan viewerResult, 1)
	var viewer photoViewer
	var imageTarget, audioTarget inbox.MediaKey
	var videoTarget bool
	attachments := attachments{store: s, stickerJobs: make(chan stickerRequest, 1), stickerResults: make(chan stickerResult), jobs: make(chan attachmentJob, 4), results: make(chan attachmentResult, 1)}
	go attachments.loadStickers(ctx, c, feed)
	attachmentsStopped := make(chan struct{})
	go func() { defer close(attachmentsStopped); attachments.run(ctx, c, s, feed) }()
	type onceResult struct {
		chat, id string
		preview  []byte
		err      error
	}
	onceJobs := make(chan [2]string, 1)
	onceDone := make(chan onceResult, 1)
	syncNow := make(chan bool, 1)
	pinSyncDone := make(chan error, 1)
	historyRequests := make(chan string, 1)
	historySent := make(chan historyRequest, 1)
	historyStopped := make(chan struct{})
	repairNow := make(chan struct{}, 1)
	repairDone := make(chan bool, 1)
	expireNow := make(chan time.Time, 1)
	expireDone := make(chan time.Duration, 1)
	done := make(chan struct{})
	sendDone := make(chan struct{})
	starDone := make(chan string, 1)
	starPending := false
	avatarDone := make(chan string, 1)
	type textJob struct{ chat, text, replyID string }
	sendJobs := make(chan textJob, 1)
	sent := make(chan error, 1)
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-expireNow:
				more, err := s.ExpireMessages(ctx, inbox.HistoryCutoff(now))
				if err == nil && !more {
					more, err = s.TrimPreviews(ctx)
				}
				delay := time.Hour
				if err != nil && ctx.Err() == nil {
					fmt.Printf("Expire local messages: %v\n", err)
					delay = time.Minute
				} else if more {
					delay = 500 * time.Millisecond
				}
				expireDone <- delay
			case <-repairNow:
				work, stop := context.WithTimeout(ctx, 10*time.Second)

				merged, err := s.ReconcileOne(work)

				stop()
				if err != nil && ctx.Err() == nil {
					select {
					case reports <- fmt.Errorf("contact merge: %w", err):
					default:
					}
				}
				select {
				case repairDone <- (err == nil && !merged):
				default:
				}
			case manual := <-syncNow:
				err := syncChatSettings(ctx, c, s, manual)
				err = errors.Join(err, syncDeletedChats(ctx, c, s))
				pinSyncDone <- err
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
			case jid := <-jobs:
				refresh := func(work context.Context) error {
					return whatsapp.RefreshAvatar(work, c, photoClient, s, jid)
				}
				err := feed.withTurn(ctx, 10*time.Second, refresh, refresh)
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
		defer close(viewerStopped)
		for {
			select {
			case <-ctx.Done():
				return
			case request := <-viewerJobs:
				result := viewerResult{ctx: request.ctx}
				result.err = feed.withBudget(request.ctx, 90*time.Second, func(work context.Context) error {
					if request.video {
						if request.save {
							if request.download {
								if err := downloadVideo(work, c, s, request.key); err != nil {
									return err
								}
								defer videoFile(mediaDiscard)
							}
							result.saveStatus = saveVideo(work)
							return nil
						}
						return downloadVideo(work, c, s, request.key)
					}
					if request.save {
						result.saveStatus = saveOriginalPhoto(work, c, s, request.key)
						return nil
					}
					var err error
					result.image, err = openConsolePhoto(work, c, s, request.key, lowMemory)
					return err
				})
				if request.save && result.saveStatus == "" {
					if request.video {
						result.saveStatus = videoError(result.err)
					} else {
						result.saveStatus = photoStatus(result.err, false)
					}
				}
				select {
				case viewerDone <- result:
				case <-ctx.Done():
					clear(result.image.Pixels)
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
				result := mediaResult{key: job.key, animate: job.animate}
				var err error
				if job.animate {
					err = feed.withBudget(job.ctx, 30*time.Second, func(work context.Context) error {
						var err error
						result.frames, err = whatsapp.LoadStickerAnimation(work, c, s, job.key, frameLimit, decodeConsoleStickerFrame)
						result.animationRead = err == nil || errors.Is(err, inbox.ErrStickerAnimationBudget)
						if result.animationRead {
							return nil
						}
						return err
					})
				} else if job.embedded {
					decode := func(work context.Context, decoder whatsapp.PreviewDecoder) (bool, error) {
						return whatsapp.RefreshEmbeddedPreviewWithDecoder(work, s, job.key, pixels, decoder)
					}
					var ready bool
					err = feed.withPreviewTurn(job.ctx, func(work context.Context) error {
						var err error
						ready, err = decode(work, compactConsolePreview)
						if err == nil && !ready {
							return errors.New("embedded thumbnail needs an idle history budget")
						}
						return err
					}, func(work context.Context) error {
						var err error
						ready, err = decode(work, consolePreview)
						return err
					})
					result.embeddedMiss = err == nil && !ready
				} else {
					decode := func(dst, data []byte, size int, sticker bool) ([]byte, error) {
						preview, err := consolePreview(dst, data, size, sticker)
						if err == nil && sticker && len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" &&
							!whatsapp.IsAnimatedSticker(data) {
							result.animationRead = true
						}
						if err == nil && sticker && whatsapp.IsAnimatedSticker(data) {
							frames, animationErr := inbox.DecodeStickerAnimationWithDecoder(job.ctx, data, frameLimit, inbox.MaxPreviewSourceSide, decodeConsoleStickerFrame)
							if animationErr == nil {
								result.frames = frames
							} else if errors.Is(animationErr, inbox.ErrStickerAnimationBudget) {
								result.animationRead = true
							} else if job.ctx.Err() == nil {
								fmt.Printf("Chat sticker animation: %v\n", animationErr)
							}
						}
						return preview, err
					}
					compact := func(work context.Context) error {
						return whatsapp.RefreshMediaWithDecoder(work, c, s, job.key, pixels, true, compactConsolePreview)
					}
					err = feed.withPreviewTurn(job.ctx, compact,
						func(work context.Context) error {
							if lowMemory {
								return whatsapp.RefreshDiskMedia(work, c, s, job.key, pixels, decode, func(ctx context.Context) error {
									return downloadConsoleThumbnail(ctx, c, s, job.key, pixels)
								})
							}
							return whatsapp.RefreshMediaWithDecoder(work, c, s, job.key, pixels, false, decode)
						})
				}
				clear(pixels)
				if err != nil && !errors.Is(err, context.Canceled) {
					if result.key.ID != "" {
						if media, lookupErr := s.Media(ctx, result.key); lookupErr == nil && media.Kind == 2 {
							_, detail := whatsapp.StickerDownloadStatus(err)
							if result.animate {
								fmt.Printf("Chat sticker animation load: %s\n", detail)
							} else {
								fmt.Printf("Chat sticker preview: %s\n", detail)
							}
						}
					}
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
				result := historyRequest{chat: jid}
				result.err = feed.withBudget(ctx, 15*time.Second, func(work context.Context) error {
					result = requestHistory(work, c, s, jid)
					return result.err
				})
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
				err := whatsapp.Send(work, c, s, job.chat, job.text, job.replyID)
				stop()
				select {
				case sent <- err:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	namesNow := make(chan struct{}, 1)
	namesStopped := make(chan struct{})
	go func() { defer close(namesStopped); new(groupNames).run(ctx, c, s, feed, namesNow) }()

	recovery := make(chan error, 1)
	owner := c.Store.GetJID()
	go func() {
		started := time.Now()
		err := whatsapp.RecoverLocalHistory(ctx, s, owner)
		fmt.Printf("Local recovery: ok=%t ms=%d\n", err == nil, time.Since(started).Milliseconds())
		recovery <- err
	}()
	recovering := true
	defer func() {
		cancel()
		<-done
		<-mediaStopped
		<-viewerStopped
		<-historyStopped
		<-namesStopped
		viewer.close()
		select {
		case result := <-viewerDone:
			clear(result.image.Pixels)
		default:
		}
		<-sendDone
		<-attachmentsStopped
		attachments.close()
		if recovering {
			<-recovery
		}
	}()
	var chats, visibleChats []inbox.Chat
	var moreChats bool
	var window chatWindow
	var messages messagePage
	var sentStamp int64
	var statusUntil time.Time
	if zone, err := s.ClockZone(ctx); err == nil {
		setLocalZone(zone)
	}
	var results *messageResults
	var search, selected, status, sentDraft, sentChat string
	drafts := make(chatDrafts)
	var offset, older, filter int
	var activeChat inbox.Chat
	forceDraw := false
	var nextRead, maintenanceAt, backgroundAt, reconcileAt, nextPerf, lastInput time.Time
	update := initialUpdate.asset
	updateStatus := initialUpdate.status()
	var checkingUpdate, downloadingUpdate bool
	nextUpdateCheck := time.Now().Add(updateCheckInterval)
	if initialUpdate.pending {
		nextUpdateCheck = time.Now().Add(3 * time.Minute)
	}
	updateResults := make(chan updateCheck, 1)
	updateDone := make(chan error, 1)
	if updateFilename == "" {
		updateStatus = ""
	}
	opening := (inbox.View{
		Selected: -1, Online: c.IsConnected() && c.IsLoggedIn(),
		Status: "Opening conversations...", Version: appVersion,
		UpdateStatus: updateStatus, CanUpdate: update.Name != "",
	}).Encode()
	render(unsafe.SliceData(opening), uint32(len(opening)), nil, 0, nil, 0)
	var readVersion, reconciledVersion uint64
	var haveView, reconciled bool
	var retryRead bool
	retryReading := func() {
		if !retryRead {
			fmt.Println("Inbox read exceeded SQLite memory; retrying")
		}
		retryRead = true
		nextRead = time.Now().Add(time.Second)
		time.Sleep(16 * time.Millisecond)
	}
	expireAt := time.Now().Add(2 * time.Second)
	var expirePending bool
	viewDirty := true
	var repairPending, pinSyncPending bool
	pinsSynced, _ := s.PinsSynced(ctx)
	contactsSynced, _ := s.ContactsSynced(ctx)
	stickersSynced, _ := s.StickersSynced(ctx)
	deletionsSynced, _ := s.DeletionsSynced(ctx)
	pinsSynced = pinsSynced && contactsSynced && stickersSynced && deletionsSynced
	var historyStatus string
	var lastBatchAge int64 = -1
	var pinRetryAt time.Time
	var syncOnConnect bool
	var maxView time.Duration
	var views int
	var lastLoop time.Time
	var maxLoop time.Duration
	samples := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}, {Name: "/gc/heap/live:bytes"}, {Name: "/memory/classes/total:bytes"}}
	var avatarPending, mediaPending bool
	var avatarsAt time.Time
	var avatarAhead int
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
	avatarCache := make(map[string]cachedAvatar, 12)
	var avatarClock uint64
	var avatarReadAt time.Time
	avatarFor := func(jid string) ([]byte, int64, error) {
		avatarClock++
		cached, ok := avatarCache[jid]
		if ok {
			cached.used = avatarClock
			avatarCache[jid] = cached
			if !cached.stale {
				return cached.data, cached.checked, nil
			}
		}
		if viewer.ctx != nil || feed.importing.Load() && !mediaMemoryAvailable(768<<10) {
			if avatarReadAt.IsZero() {
				avatarReadAt = time.Now().Add(3 * time.Second)
			}
			return cached.data, cached.checked, nil
		}
		photo, checked, err := s.Avatar(ctx, jid)
		if err != nil {
			return nil, 0, err
		}
		if !ok && len(avatarCache) >= 12 {
			oldestJID := ""
			var oldest uint64
			for key, cached := range avatarCache {
				if oldestJID == "" || cached.used < oldest {
					oldestJID, oldest = key, cached.used
				}
			}
			delete(avatarCache, oldestJID)
		}
		avatarCache[jid] = cachedAvatar{data: photo, checked: checked, used: avatarClock}
		return photo, checked, nil
	}
	type stickerTraits struct{ animated, sound, animationUnknown bool }
	traits := make(map[inbox.MediaKey]stickerTraits, inbox.ViewMessages)
	animations := make(map[inbox.MediaKey]*stickerPlayback, inbox.ViewMediaSlots)
	animationRetry := make(map[inbox.MediaKey]time.Time, inbox.ViewMessages)
	var lastSlots previewSlots
	var lastPacket, lastPhotos []byte
	packet := make([]byte, inbox.ViewSize)
	photos := make([]byte, inbox.ViewPhotoSize)
	pending := false
	var unlinkResult chan error
	var onceTarget, onceChat string
	var oncePreview []byte
	var onceUntil time.Time
	var oncePending bool
	composing, replying := false, false
	var replyID string
	wasOnline, wasImporting, wasStale := false, false, false
	var namesAt time.Time
	namedSoon := make(map[string]bool)
	lastPoll := time.Now()
	var lastReset time.Time
	for ctx.Err() == nil {
		key := input()
		if key&replyAction != 0 {
			replying = true
			replyID = replyTarget(key, layoutRevision, layoutIDs)
			key = 512
		} else if key == 512 {
			replying, replyID = false, ""
		}
		lid := lidClosed()
		closed, resumed := lid&1 != 0, lid&2 != 0
		reopened := consoleClosed.Swap(closed) && !closed
		online := c.IsConnected() && c.IsLoggedIn()
		poll := time.Now()
		if reopened || resumed {
			lastInput, viewDirty, nextRead = poll, true, time.Time{}
			if !online && !c.IsConnected() {
				select {
				case feed.resume <- struct{}{}:
				default:
				}
			} else if resumed && online && (missedHeartbeat.Load() || poll.Sub(lastPoll) > 30*time.Second) && poll.Sub(lastReset) > 30*time.Second {
				lastReset = poll
				c.ResetConnection()
				online = false
			}
			fmt.Printf("Resume: apt=%t online=%t reset=%t\n", resumed, online, lastReset == poll)
		}
		lastPoll = poll
		ack := key != 0 && key != 512
		forceDraw = forceDraw || ack
		if message, changed := attachments.tick(); changed {
			if message != "" {
				status = message
				statusUntil = time.Now().Add(3 * time.Second)
			}
			if attachments.photoFailed {
				attachments.photoFailed = false
				if drafts[attachments.photoChat] == "" {
					drafts.set(attachments.photoChat, attachments.photoCaption)
				}
			}
			viewDirty = true
		}
		if key&attachmentAction != 0 {
			action := key & 31
			if cancelMedia != nil && attachments.mode == attachClosed && action == 10 {
				cancelMedia()
			}
			sending := action == 5 && attachments.mode != attachFiles && attachments.mode != attachRecording ||
				action >= 20 && action < 20+inbox.ViewStickerSlots
			if !sending || online {
				photoBefore := attachments.photoPending
				if updated := attachments.action(ctx, action, selected, drafts[selected]); updated != "" {
					drafts.set(selected, updated)
				}
				if attachments.photoPending && !photoBefore {
					drafts.set(selected, "")
					older = 0
				}
				if attachments.mode == attachClosed && attachments.label != "" {
					status = attachments.label
				}
			} else {
				attachments.label = "Connect to send"
			}
			viewDirty = true
			key = 0
		}
		if key&scrollChats != 0 {
			rows := int(key&0xff) - 128
			if rows < 0 || moreChats {
				offset = max(0, offset+rows)
				avatarAhead = 0
			}
			lastInput = time.Now()
			viewDirty = true
			key = 0
		}
		if key == 0x8000000 && selected == layoutChat && attachments.mode == attachClosed {
			if !starPending {
				var id string
				for _, visibleID := range layoutIDs {
					if visibleID != "" && visibleID != sendingID {
						id = visibleID
					}
				}
				if id != "" {
					starPending = true
					status = "Saving message..."
					go func(target inbox.MediaKey) {
						work, cancel := context.WithTimeout(ctx, 25*time.Second)
						defer cancel()
						sticker, favoriteErr := whatsapp.SaveFavoriteFromMessage(work, s, target)
						starErr := whatsapp.StarMessage(work, c, s, target)
						switch {
						case starErr == nil && sticker != nil:
							starDone <- "Starred and added to Favorites"
						case starErr == nil && favoriteErr == nil:
							starDone <- "Message starred"
						case starErr == nil:
							starDone <- "Starred. Could not save sticker."
						case sticker != nil:
							starDone <- "Sticker saved. Message not starred."
						default:
							starDone <- "Could not star message"
						}
						if sticker != nil {
							_ = feed.withBudget(ctx, 20*time.Second, func(download context.Context) error {
								data, err := whatsapp.DownloadSticker(download, c, s, target, sticker)
								if err == nil && !saveFavoriteFile(sticker.GetFileSHA256(), data) {
									fmt.Println("Favorite sticker could not be saved to SD")
								}
								clear(data)
								return err
							})
						}
					}(inbox.MediaKey{JID: layoutChat, ID: id})
				}
			}
			viewDirty = true
			key = 0
		}
		select {
		case message := <-starDone:
			starPending = false
			status, viewDirty = message, true
		default:
		}
		if (key == 0x2000000 || key == 0x80000 && imageTarget.ID == "" && onceTarget == "") &&
			viewer.ctx == nil && audioTarget.ID != "" && attachments.mode == attachClosed {
			if attachments.playing && attachments.playTarget == audioTarget {
				attachments.togglePlayer()
				status = ""
			} else if attachments.replay(audioTarget) {
				status = ""
			} else if !attachments.loading && online {
				attachments.stopPlayer()
				attachments.loading = true
				attachments.playTarget = audioTarget
				attachments.jobs <- attachmentJob{key: audioTarget}
				status = ""
			}
			viewDirty = true
			key = 0
		}
		if key&exit != 0 {
			return nil
		}
		now := time.Now()
		if !closed && online && haveView && updateFilename != "" && !feed.importing.Load() && now.Sub(lastInput) >= 5*time.Second && !checkingUpdate && update.Name == "" && !now.Before(nextUpdateCheck) {
			checkingUpdate = true
			updateStatus = "Checking for updates..."
			viewDirty = true
			go func() {
				work, stop := context.WithTimeout(ctx, 20*time.Second)
				defer stop()
				asset, err := checkUpdate(work, h, updateFilename)
				updateResults <- updateCheck{asset: asset, err: err}
			}()
		}
		select {
		case result := <-updateResults:
			update = result.asset
			checkingUpdate = false
			nextUpdateCheck = now.Add(updateCheckInterval)
			updateStatus = result.status()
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
			return whatsapp.ErrRevoked
		}
		stale := online && missedHeartbeat.Load()
		if wasStale != stale {
			wasStale, viewDirty = stale, true
		}
		if online != wasOnline {
			viewDirty = true
			if !online {
				feed.lastBatchMillis.Store(0)
			}
			if online {
				feed.exhausted, feed.retryDelay = false, 0
				backgroundAt = now.Add(10 * time.Second)
				avatarsAt = now.Add(2 * time.Second)
				namesAt = now.Add(3 * time.Second)
				if zone, ok := clockZone(c.ConsoleServerTimeOffset()); ok && setLocalZone(zone) {
					if err := s.SaveClockZone(ctx, zone); err != nil {
						fmt.Printf("Save clock zone: %v\n", err)
					}
				}
				syncOnConnect, pinRetryAt = true, time.Time{}
				reconcileAt = backgroundAt
				maintenanceAt = backgroundAt
				reconciled = false
			}
		}
		wasOnline = online
		importing := feed.importing.Load()
		if importing && online && !stale {
			if age := feed.batchAge(now) / 5 * 5; age != lastBatchAge {
				lastBatchAge, viewDirty = age, true
			}
		}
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
		case delay := <-expireDone:
			expireAt, expirePending = now.Add(delay), false
		case repaired := <-repairDone:
			repairPending = false
			reconciled = repaired
			if !repaired {
				reconcileAt = time.Now().Add(500 * time.Millisecond)
			}
			if selected != "" {
				if canonical, err := inbox.Canonical(ctx, s.DB, selected); err == nil && selected != canonical {
					drafts.move(selected, canonical)
					if sentChat == selected {
						sentChat = canonical
					}
					selected = canonical
					viewDirty = true
				}
			}
		case err := <-pinSyncDone:
			pinSyncPending = false
			pinRetryAt = now.Add(time.Minute)
			if err != nil && ctx.Err() == nil {
				fmt.Printf("Chat sync: %v\n", err)
				syncOnConnect = true
				if status == "Syncing chats..." {
					status = "Sync paused. Retrying soon."
				}
			} else {
				pinsSynced = true
				if status == "Syncing chats..." || status == "Sync paused. Retrying soon." {
					status = ""
				}
			}
			viewDirty = true
		case result := <-mediaDone:
			if cancelMedia != nil {
				cancelMedia()
				cancelMedia = nil
			}
			mediaPending = false
			if (result.animate || result.animationRead || len(result.frames) > 1) && result.key.JID == selected && slices.Contains(layoutIDs[:], result.key.ID) {
				if len(result.frames) > 1 {
					animations[result.key] = &stickerPlayback{frames: result.frames, slot: -1, next: now.Add(result.frames[0].Delay)}
					fmt.Printf("Chat sticker animation ready: frames=%d\n", len(result.frames))
				} else {
					animationRetry[result.key] = now.Add(time.Minute)
					if result.animationRead {
						kind := traits[result.key]
						kind.animated, kind.animationUnknown = false, false
						traits[result.key] = kind
					}
				}
			}
			if result.embeddedMiss && result.key.JID == selected && slices.Contains(layoutIDs[:], result.key.ID) {
				embeddedMisses[result.key] = struct{}{}
			}
			viewDirty = true
		case jid := <-avatarDone:
			avatarPending = false
			if cached, ok := avatarCache[jid]; ok {
				cached.stale = true
				avatarCache[jid] = cached
			}
			if len(avatarRetry) >= 128 {
				clear(avatarRetry)
			}
			avatarRetry[jid] = now.Add(2 * time.Minute)
			viewDirty = true
		default:
		}
		select {
		case err := <-reports:
			fmt.Printf("Workspace: %v\n", err)
			// Background media failures must not overwrite connection/send status.
			if !pending && !strings.HasPrefix(err.Error(), "profile photo:") && !strings.HasPrefix(err.Error(), "media preview:") {
				status = err.Error()
			}
			viewDirty = true
		default:
		}
		if (status == "Sent to WhatsApp" || status == "Photo sent") && now.After(statusUntil) {
			status, viewDirty = "", true
		}
		select {
		case err := <-sent:
			pending = false
			drafts.finish(sentChat, sentDraft, err)
			sentChat, sentDraft = "", ""
			forceDraw = true
			if errors.Is(err, whatsapp.ErrReplyUnavailable) {
				status = "Message unavailable"
			} else if errors.Is(err, whatsapp.ErrLocalAfterSend) {
				status = "Sent. Could not save on this 3DS."
			} else if err != nil {
				status = "Send unconfirmed; check phone"
			} else {
				status = "Sent to WhatsApp"
				statusUntil = now.Add(3 * time.Second)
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
		if viewer.playback(key == videoAction) {
			viewDirty = true
		}
		if key == 0x4000000 && viewer.ctx != nil && viewer.canSave() {
			select {
			case viewerJobs <- viewerRequest{ctx: viewer.ctx, key: viewer.target, video: viewer.video, save: true, download: viewer.exportOnly}:
				viewer.saving = true
				viewer.status = "Saving original to SD..."
				viewDirty = true
			default:
			}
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
			} else if videoTarget && attachments.loading {
				status = "Loading audio..."
			} else if imageTarget.ID != "" {
				media, _ := s.Media(ctx, imageTarget)
				preview, err := inbox.ViewerFromPreview(media.Preview)
				if err != nil && (media.Kind == 1 || media.Kind == inbox.VideoKind) && len(media.Embedded) > 0 {
					preview, _ = inbox.DecodeViewer(ctx, media.Embedded, 256*256)
				}
				viewer.open(ctx, imageTarget, preview)
				if videoTarget {
					attachments.stopPlayer()
					viewer.video, viewer.state, viewer.status = true, videoLoading, "Downloading video..."
					if model := videoFile(videoModel); model <= 1 && whatsapp.VideoExceedsScreen(media.Descriptor, model == 1) {
						viewer.exportOnly, viewer.finished = true, true
						viewer.state, viewer.status = videoResolution, "Video resolution too high"
					}
				}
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
			case viewerJobs <- viewerRequest{ctx: viewer.ctx, key: viewer.target, video: viewer.video}:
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
		jumped := false
		if key >= searchMessages && key < searchHit+inbox.ViewRows {
			composing = false
			switch {
			case key == searchClose:
				results = nil
			case key >= searchHit:
				if results != nil && int(key-searchHit) < len(results.hits) {
					hit := results.hits[key-searchHit]
					at, err := s.MessageOffset(ctx, selected, hit.ID)
					if err != nil {
						status = "Message unavailable"
					} else {
						older, wantedPart, jumped = at, hit.Part, true
					}
					results = nil
				}
			default:
				if key == searchMessages {
					buf := make([]byte, inbox.ViewDraft)
					n := compose(unsafe.SliceData(buf), uint32(len(buf)))
					if n >= 0 && n < int32(len(buf)) {
						results = &messageResults{query: strings.TrimSpace(string(buf[:n]))}
					}
				}
				if results != nil {
					if key == searchNext && results.more {
						results.offset += inbox.ViewRows
					}
					if key == searchPrev {
						results.offset = max(0, results.offset-inbox.ViewRows)
					}
					var err error
					results.hits, results.more, err = s.SearchMessages(ctx, selected, results.query, results.offset)
					if err != nil {
						results = nil
						status = "Search failed"
					}
				}
			}
			key, viewDirty = 0, true
		}
		if key&0x4000 != 0 {
			composing = false
			buf := make([]byte, inbox.ViewDraft)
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
			if row < len(visibleChats) {
				activeChat = visibleChats[row]
				selected = activeChat.JID
				older = 0
				wantedPart = 0
			}
			key = 0
			viewDirty = true
		}
		// Touch scroll moves a single row in the conversation list. The D-pad
		// is reserved exclusively for the active conversation's history.
		if key&prev != 0 {
			offset = max(0, offset-inbox.ViewRows)
		}
		if key&next != 0 && moreChats {
			offset += inbox.ViewRows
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
				pinSyncPending, syncOnConnect = true, false
			}
			clear(avatarRetry)
			if err := s.RetryMissingAvatars(ctx); err != nil {
				status = "Could not refresh photos"
			}
			reconcileAt = time.Time{}
			if pinSyncPending {
				status = "Syncing chats..."
			}
			if selected != "" {
				if err := s.RetryMedia(ctx, selected); err != nil {
					status = "Could not refresh photos"
				}
			}
		}
		if key&512 != 0 {
			composing = true
		}
		if key&send != 0 || (key&1024 != 0 && composing) {
			composing = false
			buf := make([]byte, inbox.ViewDraft)
			n := compose(unsafe.SliceData(buf), uint32(len(buf)))
			if n >= 0 && n < int32(len(buf)) {
				draft := string(buf[:n])
				drafts.set(selected, draft)
				if key&send != 0 && strings.TrimSpace(draft) != "" {
					if replying && replyID == "" {
						status = "Message unavailable"
					} else if !online {
						status = "Offline. Draft saved here."
					} else if pending {
						status = "Sending previous message..."
					} else {
						sentChat, sentDraft, sentStamp = selected, draft, serverNow(now)
						older = 0
						sendJobs <- textJob{selected, draft, replyID}
						pending = true
						status = "Sending..."
					}
				}
			}
			replying, replyID = false, ""
		}
		// The list query reads protocol contact names directly. Do not copy
		// the entire address book every five minutes. X still requests a refresh.
		if oncePreview != nil && (onceChat != selected || now.After(onceUntil)) {
			clear(oncePreview)
			oncePreview = nil
			viewDirty = true
		}
		urgent := feed.delivery.pending()
		backgroundReady := !urgent && !closed && online && attachments.mode == attachClosed && !attachments.playing && !attachments.loading && viewer.ctx == nil && !recovering && !composing && !pending && now.After(backgroundAt) && now.Sub(lastInput) >= 2*time.Second
		idle := backgroundReady && !importing
		if !expirePending && haveView && !importing && !recovering && !pending && !composing &&
			viewer.ctx == nil && attachments.mode == attachClosed && !attachments.playing &&
			now.Sub(lastInput) >= time.Second && !now.Before(expireAt) {
			expireNow <- now
			expirePending = true
		}
		// Refresh after visible data commits. Protocol-only writes can arrive
		// continuously during sync without changing the inbox.
		version := inboxRevision()
		if attachments.refreshStickers(ctx, now) {
			viewDirty = true
		}
		waitingForStickers := online && attachments.mode == attachStickers &&
			attachments.favoriteCount == 0 && attachments.recentCount == 0
		if (backgroundReady || waitingForStickers) && (syncOnConnect || !pinsSynced) && !pinSyncPending && !repairPending && !avatarPending && !mediaPending && !now.Before(pinRetryAt) {
			syncNow <- false
			pinSyncPending, syncOnConnect = true, false
		}
		if idle && !pinSyncPending && !repairPending && !avatarPending && !mediaPending && now.After(reconcileAt) &&
			(!reconciled || reconciledVersion != version || now.Sub(reconcileAt) > time.Minute) {
			select {
			case repairNow <- struct{}{}:
				repairPending = true
				reconciled, reconciledVersion = true, version
				reconcileAt = now.Add(10 * time.Second)
			default:
			}
		}
		if !closed && online && haveView && !recovering && !now.Before(namesAt) {
			namesAt = now.Add(groupNamesInterval)
			select {
			case namesNow <- struct{}{}:
			default:
			}
		}
		manualHistory := key&0x100000 != 0
		allowedHistory := (!urgent || manualHistory) && !closed && haveView && online && viewer.ctx == nil && attachments.mode == attachClosed && !recovering && !composing && !pending &&
			!oncePending && (manualHistory || !importing && !pinSyncPending && !mediaPending && now.Sub(lastInput) >= time.Second)
		if allowedHistory || manualHistory || feed.waiting {
			newStatus := feed.step(ctx, s.OldestMessage, now, selected, allowedHistory, manualHistory, historyRequests, historySent)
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
		avatarReadDue := !avatarReadAt.IsZero() && !now.Before(avatarReadAt) && viewer.ctx == nil
		dbChanged := urgent || (readVersion != version || retryRead) && !now.Before(nextRead)
		if !closed && (!composing || dbChanged && (!importing || urgent)) && (!retryRead || !now.Before(nextRead)) &&
			(!haveView || viewDirty || forceDraw || key != 0 || dbChanged || maintenanceDue || mediaRetryDue || avatarReadDue) {
			sequence := feed.delivery.sequence()
			viewStarted := time.Now()
			page, more, err := window.page(ctx, s.ChatPage, version, offset, filter, search, importing)
			if errors.Is(err, inbox.ErrStorageMemory) {
				retryReading()
				continue
			}
			if err != nil {
				return fmt.Errorf("load conversations: %w", err)
			}
			chats, moreChats = page, more
			if len(chats) < inbox.ViewRows && offset > 0 {
				offset = max(0, offset-max(1, inbox.ViewRows-len(chats)))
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
			var slots previewSlots
			if view.Status == "" && recovering {
				view.Status = "Restoring saved conversations..."
			}
			if view.Status == "" || (importing && !pending && unlinkResult == nil) {
				view.Status = connectionStatus(online, stale, importing, selected == "" && feed.lastBatchMillis.Load() == 0, lastBatchAge, historyStatus)
			}
			var avatarTarget string
			var scopeIDs [inbox.ViewMessages]string
			var pictureCandidate inbox.MediaKey
			var pictureKind int
			var pictureEmbedded bool
			var visiblePreviews int
			var animationCandidate inbox.MediaKey
			for _, animation := range animations {
				animation.slot = -1
			}
			avatarReadAt = time.Time{}
			previewRetryAt = time.Time{}
			imageTarget, audioTarget = inbox.MediaKey{}, inbox.MediaKey{}
			videoTarget = false
			scopeChanged := layoutChat != selected
			for row, ch := range chats {
				if ch.Name == inbox.UnnamedGroup {
					if soon := now.Add(3 * time.Second); namesAt.After(soon) && !namedSoon[ch.JID] {
						namedSoon[ch.JID] = true
						namesAt = soon
					}
				}
				stamp := ""
				if ch.Stamp > 0 {
					stamp = listTime(ch.Stamp, now)
				}
				view.Chats = append(view.Chats, inbox.ViewChat{Name: ch.Name, Preview: ch.Preview, Stamp: stamp, Unread: ch.Unread, Group: strings.HasSuffix(ch.JID, "@g.us"), Pinned: ch.Pinned})
				if photo, checked, err := avatarFor(ch.JID); err == nil {
					inbox.PutViewAvatar(photos, row, photo)
					if avatarTarget == "" && now.After(avatarRetry[ch.JID]) && whatsapp.AvatarDue(photo, checked, now.Unix()) {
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
				} else if photo, _, err := avatarFor(selected); err == nil {
					inbox.PutViewAvatar(photos, inbox.ViewRows+inbox.ViewMessages, photo)
				}
				// Keep the unread-filtered row visible while browsing it.
				if visible >= 0 && ch.Unread > 0 && filter != 1 && !closed {
					if err := s.Read(ctx, selected); errors.Is(err, inbox.ErrStorageMemory) {
						retryReading()
						continue
					} else if err != nil {
						return fmt.Errorf("mark conversation read: %w", err)
					}
				}
				msgs, err := messages.read(ctx, s.Messages, selected, older, version)
				if errors.Is(err, inbox.ErrStorageMemory) {
					retryReading()
					continue
				} else if err != nil {
					return fmt.Errorf("load messages: %w", err)
				}
				if len(msgs) == 0 && older > 0 {
					older = max(0, older-inbox.ViewMessages)
					continue
				}
				sending := pending && sentChat == selected && older == 0
				if attachments.photoPending && attachments.photoChat == selected && older == 0 {
					msgs = withSending(msgs, selected, "[Image] "+attachments.photoCaption, attachments.photoStamp)
				}
				if sending {
					msgs = withSending(msgs, selected, sentDraft, sentStamp)
				}
				var activeBody string
				if len(msgs) > 0 {
					anchor := msgs[0]
					lastPart := max(0, anchor.BodyRunes-1) / inbox.ViewBodyRunes
					newMessage := selected != textChat || anchor.ID != textMessage
					if !jumped && newMessage && key&(up|down|left|right|0x10000) == 0 && older == 0 {
						wantedPart = 0
					}
					part := wantedPart
					if part < 0 {
						part = lastPart
					}
					part = min(part, lastPart)
					activeBody, err = s.MessageText(ctx, anchor, part)
					if errors.Is(err, inbox.ErrStorageMemory) {
						retryReading()
						continue
					} else if err != nil {
						return fmt.Errorf("load message text: %w", err)
					}
					if jumped || newMessage || part != textPart {
						textFromEnd = wantedPart < 0 || (key == earlierText) ||
							(!jumped && !newMessage && part < textPart)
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
					clear(traits)
					clear(animationRetry)
					for id := range animations {
						if id.JID != selected || !slices.Contains(scopeIDs[:], id.ID) {
							delete(animations, id)
						}
					}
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
					entry := inbox.ViewMessage{QuoteAuthor: m.QuoteAuthor, QuoteText: m.QuoteText, QuoteSelf: m.QuoteJID == inbox.QuoteSelf, Body: body, Stamp: chatTime(m.Stamp), Mine: m.Outgoing, Receipt: m.Receipt}
					if view.ActiveGroup && !m.Outgoing {
						entry.Sender = m.Sender
					}
					if m.HasMedia {
						entry.MediaKind = uint8(m.Media.Kind)
					} else if m.QuoteText == "" && strings.HasPrefix(m.Body, "[Image]") {
						entry.MediaKind = 1
					} else if m.QuoteText == "" && strings.HasPrefix(m.Body, "[Sticker]") {
						entry.MediaKind = 2
					}
					if i == 0 && view.TextEarlier {
						entry.MediaKind = 0
					}
					shown := visibleMask&(1<<index) != 0
					mediaKey := inbox.MediaKey{JID: selected, ID: m.ID}
					var sticker stickerTraits
					if shown && entry.MediaKind == 2 && m.HasMedia {
						var ok bool
						sticker, ok = traits[mediaKey]
						if !ok {
							if descriptor, err := whatsapp.ChatSticker(ctx, s, mediaKey); err == nil {
								sticker = stickerTraits{descriptor.GetIsAnimated(), descriptor.GetAudioMessage() != nil, !descriptor.GetIsAnimated()}
								traits[mediaKey] = sticker
							}
						}
					}
					if entry.MediaKind == 3 || sticker.sound {
						entry.AudioActive = attachments.playTarget == mediaKey && (attachments.playing || attachments.loading)
						if shown {
							audioTarget = mediaKey
						}
					}
					if visibleMask&(1<<index) != 0 && m.ID != sendingID && (entry.MediaKind == 1 || entry.MediaKind == inbox.VideoKind) {
						videoTarget = entry.MediaKind == inbox.VideoKind
						imageTarget = inbox.MediaKey{JID: selected, ID: m.ID}
					}
					if viewer.ctx == nil && oncePreview == nil && slot < inbox.ViewMediaSlots && visibleMask&(1<<index) != 0 && m.HasMedia && (m.Media.Kind <= 2 || m.Media.Kind == inbox.VideoKind) {
						if animation := animations[mediaKey]; animation != nil {
							animation.slot = int(slot)
							inbox.PutViewMedia(photos, int(slot), animation.frames[animation.index].Pixels)
							slot++
							visiblePreviews++
							entry.PreviewSlot = slot
						} else if m.HasPreview {
							if (sticker.animated || sticker.animationUnknown) && animationCandidate.ID == "" && !now.Before(animationRetry[mediaKey]) {
								animationCandidate = mediaKey
							}
							if version != readVersion || !lastSlots.reuse(mediaKey, lastPhotos, photos, int(slot)) {
								preview, _ := s.CachedPreview(ctx, mediaKey)
								inbox.PutViewMedia(photos, int(slot), preview)
							}
							if photos[inbox.ViewAvatarSize+int(slot)*inbox.MediaStride] != 0 {
								slots[slot] = mediaKey
								slot++
								visiblePreviews++
								entry.PreviewSlot = slot
							}
						} else {
							_, triedEmbedded := embeddedMisses[mediaKey]
							local := m.HasEmbedded && !triedEmbedded
							if (sticker.animated || sticker.animationUnknown) && !local && !m.Media.PreviewDue(now.Unix()) &&
								animationCandidate.ID == "" && !now.Before(animationRetry[mediaKey]) {
								animationCandidate = mediaKey
							}
							if local || m.Media.Kind != inbox.VideoKind && online && m.Media.PreviewDue(now.Unix()) {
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
				view.Draft = drafts[selected]
				if sending && view.Draft == sentDraft {
					view.Draft = ""
				}
			}
			for id, animation := range animations {
				if animation.slot < 0 {
					delete(animations, id)
				}
			}
			// An animation whose thumbnail is already visible should not wait
			// for every other original to download or time out.
			animate := !pictureEmbedded && animationCandidate.ID != "" && online
			if animate {
				pictureCandidate = animationCandidate
			}
			if pictureEmbedded && mediaPending && !mediaEmbedded && cancelMedia != nil {
				cancelMedia()
			}
			if !urgent && pictureCandidate.ID != "" && !mediaPending && !oncePending && viewer.ctx == nil &&
				attachments.mode == attachClosed && !attachments.loading && !attachments.playing {
				var jobContext context.Context
				jobContext, cancelMedia = context.WithCancel(ctx)
				mediaJobs <- mediaJob{key: pictureCandidate, ctx: jobContext, embedded: pictureEmbedded, animate: animate}
				mediaPending = true
				mediaEmbedded = pictureEmbedded
				pictureToLoad = pictureCandidate
			}
			if avatarTarget == "" && idle {
				for checks := 0; avatarAhead < len(window.rows) && avatarTarget == "" && checks < 3; checks++ {
					jid := window.rows[avatarAhead].JID
					avatarAhead++
					if photo, checked, err := s.Avatar(ctx, jid); err == nil && now.After(avatarRetry[jid]) &&
						whatsapp.AvatarDue(photo, checked, now.Unix()) {
						avatarTarget = jid
					}
				}
			}
			avatarsReady := !urgent && online && attachments.mode == attachClosed && !attachments.playing && !attachments.loading &&
				viewer.ctx == nil && !recovering && !composing && !pending && now.After(avatarsAt) && now.Sub(lastInput) >= 700*time.Millisecond
			if avatarsReady && pictureCandidate.ID == "" && !pinSyncPending && !repairPending && !mediaPending && !avatarPending && avatarTarget != "" {
				jobs <- avatarTarget
				avatarPending = true
			}
			if oncePending {
				view.Status = "Opening view-once photo..."
			} else if onceTarget != "" && view.Status == "Connected" {
				view.Status = "Y: Open view-once photo"
			} else if imageTarget.ID != "" && view.Status == "Connected" {
				view.Status = "Y: Open photo"
				if videoTarget {
					view.Status = "Y: Open video"
				}
			}
			view.AudioAvailable = audioTarget.ID != ""
			view.AudioPlaying = attachments.playing && !attachments.paused
			view.AudioLoading = attachments.loading
			view.AudioProgress = attachments.progress
			view.AudioModifier = imageTarget.ID != "" || onceTarget != ""
			view.CameraPhoto = attachments.camera
			view.FrontCamera = attachments.cameraFront
			view.CameraReady = attachments.cameraReady
			if attachments.mode != attachClosed {
				view.Attachment = attachments.mode
				view.Status = attachments.label
				view.ViewerOpen = attachments.mode == attachPreview ||
					(attachments.mode == attachSending && attachments.previous == attachPreview)
			}
			if attachments.mode == attachStickers {
				view.StickerCount = uint8(attachments.stickersOnPage())
				view.StickerSection = attachments.stickerSection
				view.StickerUnavailable = attachments.stickerUnavailable
				view.StickerFocus = uint8(attachments.stickerFocus)
				view.StickerPreviousPage = attachments.stickerPage > 0
				view.StickerNextPage = (attachments.stickerPage+1)*inbox.ViewStickerSlots < attachments.stickerCount()
				for slot, preview := range attachments.stickerPreviews {
					inbox.PutViewMedia(photos, inbox.ViewMediaSlots+slot, preview)
				}
				if motion := attachments.stickerMotion; motion != nil && motion.slot == attachments.stickerFocus {
					inbox.PutViewMedia(photos, inbox.ViewMediaSlots+motion.slot, motion.frames[motion.index].Pixels)
				}
			}
			if attachments.mode == attachFiles || attachments.mode == attachPreview {
				clear(slots[:])
				clear(photos[inbox.ViewAvatarSize:inbox.ActiveAvatarOffset])
				for index := range inbox.ViewMediaSlots {
					inbox.PutViewMedia(photos, index, attachments.thumbnails[index])
				}
			}
			if viewer.ctx != nil {
				view.ViewerOpen = true
				view.CanSavePhoto = viewer.canSave()
				view.VideoState = viewer.state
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

			if results != nil {
				view.SearchResults, view.SearchPrevious, view.SearchNext = true, results.offset > 0, results.more
				view.Selected, view.Chats = -1, nil
				for _, hit := range results.hits {
					sender := view.ActiveName
					if view.ActiveGroup && hit.Sender != "" {
						sender = hit.Sender
					}
					if hit.Outgoing {
						sender = ""
					}
					date := time.Unix(hit.Stamp, 0).In(localZone).Format("02/01")
					view.Chats = append(view.Chats, inbox.ViewChat{Outgoing: hit.Outgoing, Name: date + "  " + sender, Preview: hit.Excerpt, Stamp: chatTime(hit.Stamp)})
				}
			}
			view.EncodeInto(packet)
			submitted := scopeChanged || forceDraw || !bytes.Equal(packet, lastPacket) || !bytes.Equal(photos, lastPhotos)
			if submitted {
				layoutChat, layoutIDs = selected, scopeIDs
				layoutRevision++
				var pixels []byte
				if !bytes.Equal(photos, lastPhotos) {
					pixels = photos
				}
				render(unsafe.SliceData(packet), uint32(len(packet)), nil, layoutRevision, unsafe.SliceData(pixels), uint32(len(pixels)))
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
					lastPacket = make([]byte, inbox.ViewSize)
				}
				lastPacket, packet = packet, lastPacket
				lastPhotos, photos = photos, lastPhotos
				forceDraw = false
			}
			feed.delivery.refreshed(sequence, viewStarted, submitted, importing)
			lastSlots = slots
			visibleChats = chats
			elapsed := time.Since(viewStarted)
			if elapsed > maxView {
				maxView = elapsed
			}
			views++
			haveView, viewDirty, readVersion = true, false, version
			retryRead = false
			nextRead = time.Now().Add(500 * time.Millisecond)
			if importing {
				nextRead = time.Now().Add(1500 * time.Millisecond)
			}
			if idle && !repairPending {
				maintenanceAt = now.Add(30 * time.Second)
			}
		}
		if !closed && len(lastPhotos) == inbox.ViewPhotoSize && viewer.ctx == nil && oncePreview == nil &&
			(attachments.mode == attachClosed || attachments.mode == attachStickers) && !composing {
			changed := false
			if attachments.mode == attachStickers {
				if motion := attachments.stickerMotion; motion != nil && motion.slot == attachments.stickerFocus && motion.advance(now) {
					inbox.PutViewMedia(lastPhotos, inbox.ViewMediaSlots+motion.slot, motion.frames[motion.index].Pixels)
					changed = true
				}
			} else {
				for _, animation := range animations {
					if animation.advance(now) {
						inbox.PutViewMedia(lastPhotos, animation.slot, animation.frames[animation.index].Pixels)
						changed = true
					}
				}
			}
			if changed {
				render(unsafe.SliceData(lastPacket), uint32(len(lastPacket)), nil, layoutRevision,
					unsafe.SliceData(lastPhotos), uint32(len(lastPhotos)))
			}
		}
		if closed && attachments.mode == attachClosed && !attachments.playing {
			time.Sleep(150 * time.Millisecond)
		} else if now.Sub(lastInput) < 3*time.Second || attachments.mode != attachClosed || len(animations) > 0 {
			time.Sleep(12 * time.Millisecond)
		} else {
			time.Sleep(30 * time.Millisecond)
		}
	}
	return ctx.Err()
}
