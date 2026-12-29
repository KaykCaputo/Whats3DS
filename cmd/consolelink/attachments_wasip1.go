//go:build wasip1

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"io"
	"time"
	"unsafe"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"

	"whats3ds/internal/inbox"
	"whats3ds/internal/whatsapp"
)

//go:wasmimport ctr stickerfavorite
func nativeStickerFavorite(op uint32, hash, data *byte, size uint32) uint32

func savedFavorite(hash []byte) []byte {
	if len(hash) != sha256.Size {
		return nil
	}
	size := nativeStickerFavorite(0, unsafe.SliceData(hash), nil, 0)
	if size < 12 || size > 512<<10 {
		return nil
	}
	data := make([]byte, size)
	if nativeStickerFavorite(1, unsafe.SliceData(hash), unsafe.SliceData(data), size) != size ||
		sha256.Sum256(data) != *(*[sha256.Size]byte)(hash) {
		clear(data)
		return nil
	}
	return data
}

func saveFavoriteFile(hash, data []byte) bool {
	return len(hash) == sha256.Size && len(data) >= 12 && len(data) <= 512<<10 &&
		sha256.Sum256(data) == *(*[sha256.Size]byte)(hash) &&
		nativeStickerFavorite(2, unsafe.SliceData(hash), unsafe.SliceData(data), uint32(len(data))) == uint32(len(data))
}

//go:wasmimport ctr attachcmd
func attachmentCommand(command uint32) uint32

//go:wasmimport ctr attachread
func attachmentRead(kind uint32, bytes *byte, size uint32) uint32

//go:wasmimport ctr voicebegin
func voiceBegin(bytes *byte, size uint32) uint32

//go:wasmimport ctr voicetick
func voiceTick() uint32

const attachmentAction = 0x1000000

const (
	attachClosed uint8 = iota
	attachMenu
	attachFiles
	attachPreview
	attachRecording
	attachVoice
	attachSending
	attachStickers
	attachCamera
	attachSound
)

//go:wasmimport ctr attachvoice
func attachmentVoice(ptr *byte, size, offset uint32) uint32

type recordedVoice struct {
	offset uint32
}

func (voice *recordedVoice) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	n := attachmentVoice(unsafe.SliceData(dst), uint32(len(dst)), voice.offset)
	if n == 0 {
		return 0, io.EOF
	}
	voice.offset += n
	return int(n), nil
}

type attachmentJob struct {
	chat, caption string
	key           inbox.MediaKey
	data          []byte
	kind          int
	seconds       uint32
	sticker       *waE2E.StickerMessage
	attempt       uint64
	deadline      time.Time
	thumbnail     []byte
	photo         bool
}

type attachmentResult struct {
	data    []byte
	err     error
	attempt uint64
	photo   bool
}

type stickerRequest struct {
	ctx         context.Context
	descriptor  *waE2E.StickerMessage
	key         inbox.MediaKey
	slot        int
	local       int // -1 for a synced sticker
	send        bool
	animate     bool
	motionOnly  bool
	favorite    bool
	archiveOnly bool
}

const (
	stickersSD uint8 = iota
	stickersRecent
	stickersFavorite
	stickersChat
)

type stickerResult struct {
	ctx           context.Context
	slot          int
	send          bool
	motionOnly    bool
	archiveOnly   bool
	animationRead bool
	frames        []inbox.StickerFrame
	descriptor    *waE2E.StickerMessage
	data, preview []byte
	label         string
}

type attachments struct {
	store                                  inbox.Store
	favoriteCount, recentCount, localCount int
	chatStickers                           []inbox.MediaKey
	stickerPage, stickerFocus, stickerNext int
	stickerSection                         uint8
	stickerEntries                         [inbox.ViewStickerSlots]stickerRequest
	stickerLoading                         bool
	stickerNoAnimation                     [inbox.ViewStickerSlots]bool
	stickerMotion                          *stickerPlayback
	stickerPoll                            time.Time
	recentHead                             [32]byte
	recentStamp                            int64
	stickerSendPending                     bool
	stickerAttempt, stickerUpload          uint64
	stickerDeadline                        time.Time
	stickerUnavailable                     uint8
	favoriteSaveNext                       int
	stickerCtx                             context.Context
	stickerParent                          context.Context
	cancelSticker                          context.CancelFunc
	stickerPreviews                        [inbox.ViewStickerSlots][]byte
	stickerJobs                            chan stickerRequest
	stickerResults                         chan stickerResult
	mode, previous                         uint8
	kind                                   int
	seconds                                uint32
	chat, label                            string
	recordedAt                             time.Time
	recordedSeconds                        int
	loading                                bool
	playing                                bool
	paused                                 bool
	progress                               uint8
	playTarget                             inbox.MediaKey
	lastVoice                              []byte
	lastVoiceKey                           inbox.MediaKey
	photoPending                           bool
	photoFailed                            bool
	photoChat, photoCaption                string
	photoStamp                             int64
	thumbnails                             [inbox.ViewMediaSlots][]byte
	camera                                 bool
	cameraFront                            bool
	cameraReady                            bool
	cameraRunning                          bool
	jobs                                   chan attachmentJob
	results                                chan attachmentResult
}

func (a *attachments) run(ctx context.Context, c *whatsmeow.Client, s inbox.Store, feed *historyFeed) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-a.jobs:
			result := attachmentResult{attempt: job.attempt, photo: job.photo}
			parent, cancel := ctx, func() {}
			if !job.deadline.IsZero() {
				parent, cancel = context.WithDeadline(ctx, job.deadline)
			}
			if job.key.ID != "" {
				download := func(work context.Context) error {
					var err error
					result.data, err = whatsapp.DownloadVoice(work, c, s, job.key)
					return err
				}
				result.err = feed.withTurn(parent, 20*time.Second, download, download)
				cancel()
				select {
				case a.results <- result:
				case <-ctx.Done():
					clear(result.data)
					return
				}
				continue
			}
			send := func(work context.Context) error {
				if job.kind == 3 {
					fmt.Println("Uploading voice message")
					if nativeMediaFile(mediaOpen, nil, 0, 0) != 0 {
						return errors.New("Could not open upload file on SD")
					}
					defer nativeMediaFile(mediaDiscard, nil, 0, 0)
					return whatsapp.SendVoice(work, c, s, job.chat, job.seconds, &recordedVoice{}, &mediaFile{ctx: work})
				}
				if job.kind == 2 {
					return whatsapp.SendSticker(work, c, s, job.chat, job.data, job.sticker)
				}
				return whatsapp.SendAttachment(work, c, s, job.chat, job.caption, job.kind, job.seconds, job.data, job.thumbnail)
			}
			if job.kind == 2 {
				result.err = feed.withBudget(parent, 60*time.Second, send)
			} else {
				// Return nil so the scheduler cannot retry a failed upload.
				once := func(work context.Context) error {
					result.err = send(work)
					return nil
				}
				if err := feed.withTurn(parent, 45*time.Second, once, once); err != nil {
					result.err = err
				}
			}
			cancel()
			clear(job.data)
			select {
			case a.results <- result:
			case <-ctx.Done():
				clear(result.data)
				return
			}
		}
	}
}

func readAttachment(kind uint32) []byte {
	size := attachmentRead(kind, nil, 0)
	if size == 0 || size > 768<<10 {
		return nil
	}
	data := make([]byte, size)
	if attachmentRead(kind, unsafe.SliceData(data), size) != size {
		clear(data)
		return nil
	}
	return data
}

func readAttachmentThumbnail(index uint32) []byte {
	kind := 4 + index
	size := attachmentRead(kind, nil, 0)
	if size != inbox.PreviewBytes {
		return nil
	}
	data := make([]byte, size)
	if attachmentRead(kind, unsafe.SliceData(data), size) != size {
		clear(data)
		return nil
	}
	return data
}

func (a *attachments) loadThumbnails() {
	for i := range a.thumbnails {
		a.thumbnails[i] = readAttachmentThumbnail(uint32(i))
	}
}

func (a *attachments) stepThumbnails(next bool) {
	if a.thumbnails[0] == nil || a.thumbnails[1] == nil || a.thumbnails[2] == nil {
		a.loadThumbnails()
	} else if next {
		a.thumbnails[0], a.thumbnails[1] = a.thumbnails[1], a.thumbnails[2]
		a.thumbnails[2] = readAttachmentThumbnail(2)
	} else {
		a.thumbnails[2], a.thumbnails[1] = a.thumbnails[1], a.thumbnails[0]
		a.thumbnails[0] = readAttachmentThumbnail(0)
	}
}

func (a *attachments) stopStickerRequest() {
	if a.cancelSticker != nil {
		a.cancelSticker()
	}
	a.stickerCtx, a.cancelSticker = nil, nil
	a.stickerSendPending = false
	a.stickerLoading = false
	a.stickerMotion = nil
	clear(a.stickerNoAnimation[:])
}

func (a *attachments) stickerCount() int {
	switch a.stickerSection {
	case stickersChat:
		return len(a.chatStickers)
	case stickersRecent:
		return a.recentCount
	case stickersFavorite:
		return a.favoriteCount
	default:
		return a.localCount
	}
}

func (a *attachments) stickersOnPage() int {
	return max(0, min(inbox.ViewStickerSlots, a.stickerCount()-a.stickerPage*inbox.ViewStickerSlots))
}

func (a *attachments) stickerPageLabel() string {
	pages := max(1, (a.stickerCount()+inbox.ViewStickerSlots-1)/inbox.ViewStickerSlots)
	return fmt.Sprintf("Page %d of %d", a.stickerPage+1, pages)
}

func (a *attachments) refreshStickers(ctx context.Context, now time.Time) bool {
	if a.mode != attachStickers || a.stickerSendPending || now.Before(a.stickerPoll) {
		return false
	}
	a.stickerPoll = now.Add(2 * time.Second)
	favorites, recent, _, err := whatsapp.StickerCounts(ctx, a.store, a.chat)
	if err != nil {
		return false
	}
	previousCount := a.stickerCount()
	a.favoriteCount, a.recentCount = favorites, recent
	headChanged := false
	if a.stickerSection == stickersRecent {
		if hash, stamp, err := whatsapp.RecentStickerHead(ctx, a.store); err == nil {
			headChanged = hash != a.recentHead || stamp != a.recentStamp
			a.recentHead, a.recentStamp = hash, stamp
		}
	}
	if previousCount == a.stickerCount() && !headChanged {
		return false
	}
	if a.stickerCount() == 0 {
		a.stopStickerRequest()
		clear(a.stickerPreviews[:])
		clear(a.stickerEntries[:])
		a.label = "No stickers in this list"
	} else {
		a.openStickerPage(ctx, min(a.stickerPage, (a.stickerCount()-1)/inbox.ViewStickerSlots))
	}
	return true
}

func (a *attachments) openStickerPage(ctx context.Context, page int) {
	if page < 0 || page*inbox.ViewStickerSlots >= a.stickerCount() {
		return
	}
	a.stopStickerRequest()
	a.stickerParent = ctx
	clear(a.stickerPreviews[:])
	clear(a.stickerEntries[:])
	a.stickerUnavailable = 0
	a.stickerPage, a.stickerFocus, a.stickerNext = page, 0, 0
	a.label = a.stickerPageLabel()
	a.stickerCtx, a.cancelSticker = context.WithCancel(ctx)
	// Populate all ready tiles before waiting for the first network request.
	for slot := range a.stickersOnPage() {
		req, err := a.readStickerEntry(slot)
		if err != nil {
			a.stickerUnavailable |= 1 << slot
			fmt.Printf("Sticker catalog page: entry unavailable (%T)\n", err)
			continue
		}
		a.stickerEntries[slot] = req
		if req.descriptor == nil {
			continue
		}
		if preview, _ := a.store.StickerThumbnail(ctx, req.descriptor.GetFileSHA256()); len(preview) > 0 {
			a.stickerPreviews[slot] = preview
		} else if req.key.ID != "" {
			a.stickerPreviews[slot], _ = a.store.CachedPreview(ctx, req.key)
		}
	}
	a.queueStickerPreview()
}

func (a *attachments) readStickerEntry(slot int) (stickerRequest, error) {
	req := stickerRequest{ctx: a.stickerCtx, slot: slot, local: -1}
	var err error
	index := a.stickerPage*inbox.ViewStickerSlots + slot
	switch a.stickerSection {
	case stickersChat:
		req.key = a.chatStickers[index]
		req.descriptor, err = whatsapp.ChatSticker(req.ctx, a.store, req.key)
	case stickersRecent:
		req.descriptor, err = whatsapp.RecentSticker(req.ctx, a.store, index)
	case stickersFavorite:
		req.descriptor, err = whatsapp.FavoriteSticker(req.ctx, a.store, index)
		req.favorite = true
	default:
		req.local = index
	}
	return req, err
}

func (a *attachments) stickerRequest(slot int) (stickerRequest, error) {
	req := a.stickerEntries[slot]
	if req.ctx == nil {
		return req, errors.New("sticker entry unavailable")
	}
	req.ctx = a.stickerCtx
	return req, nil
}

func (a *attachments) selectStickerSection(ctx context.Context, section uint8) {
	a.stickerSection = section
	a.chatStickers = nil
	if section == stickersChat {
		var err error
		a.chatStickers, err = whatsapp.ConversationStickerKeys(ctx, a.store, a.chat)
		if err != nil {
			a.stopStickerRequest()
			a.label = "Could not open the sticker list"
			return
		}
	}
	if section == stickersSD {
		a.localCount = int(attachmentCommand(9))
	} else if section == stickersFavorite {
		a.favoriteSaveNext = 0
	}
	if section == stickersRecent {
		a.recentHead, a.recentStamp, _ = whatsapp.RecentStickerHead(ctx, a.store)
	}
	fmt.Printf("Sticker catalog opened: section=%d entries=%d\n", section, a.stickerCount())
	a.stickerPage, a.stickerFocus = 0, 0
	if a.stickerCount() > 0 {
		a.openStickerPage(ctx, 0)
		return
	}
	a.stopStickerRequest()
	clear(a.stickerEntries[:])
	clear(a.stickerPreviews[:])
	a.label = "No stickers in this list"
	if section == stickersSD {
		a.label = "Copy WebP to /3ds/whats3ds/stickers"
	}
}

func (a *attachments) queueSticker(req stickerRequest) {
	select {
	case <-a.stickerJobs:
	default:
	}
	a.stickerLoading = true
	a.stickerJobs <- req
}

func (a *attachments) queueStickerPreview() {
	if a.stickerLoading || a.stickerSendPending {
		return
	}
	for a.stickerNext < a.stickersOnPage() {
		slot := a.stickerNext
		a.stickerNext++
		if a.stickerPreviews[slot] != nil {
			continue
		}
		if req, err := a.stickerRequest(slot); err == nil {
			if req.key.ID != "" {
				if data, _ := a.store.CachedPreview(req.ctx, req.key); len(data) > 0 {
					a.stickerPreviews[slot] = data
					continue
				}
			}
			req.animate = slot == a.stickerFocus
			a.queueSticker(req)
			return
		}
	}
	slot := a.stickerFocus
	if slot < a.stickersOnPage() && len(a.stickerPreviews[slot]) > 0 && !a.stickerNoAnimation[slot] &&
		(a.stickerMotion == nil || a.stickerMotion.slot != slot) {
		if req, err := a.stickerRequest(slot); err == nil {
			req.animate, req.motionOnly = true, true
			a.queueSticker(req)
			return
		}
	}
	if a.stickerSection == stickersFavorite && a.favoriteSaveNext < a.favoriteCount {
		index := a.favoriteSaveNext
		a.favoriteSaveNext++
		descriptor, err := whatsapp.FavoriteSticker(a.stickerCtx, a.store, index)
		if err == nil {
			a.queueSticker(stickerRequest{ctx: a.stickerCtx, descriptor: descriptor, local: -1,
				favorite: true, archiveOnly: true})
		}
	}
}

func (a *attachments) sendSticker(ctx context.Context, slot int) {
	if slot < 0 || slot >= a.stickersOnPage() || a.stickerSendPending && a.stickerFocus == slot {
		return
	}
	a.stopStickerRequest()
	a.stickerFocus = slot
	a.stickerCtx, a.cancelSticker = context.WithTimeout(ctx, 45*time.Second)
	req, err := a.stickerRequest(slot)
	if err != nil {
		a.label = "Sticker unavailable"
		return
	}
	req.send = true
	a.stickerSendPending = true
	a.label = "Opening sticker..."
	a.queueSticker(req)
}

func (a *attachments) loadStickers(ctx context.Context, c *whatsmeow.Client, feed *historyFeed) {
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-a.stickerJobs:
			res := stickerResult{ctx: req.ctx, slot: req.slot, send: req.send, motionOnly: req.motionOnly,
				archiveOnly: req.archiveOnly, descriptor: req.descriptor}
			if req.ctx.Err() != nil {
				continue
			}
			timeout := 75 * time.Second
			if !req.send {
				timeout = 30 * time.Second
			}
			if req.archiveOnly {
				timeout = 18 * time.Second
			}
			parent, stop := context.WithTimeout(req.ctx, timeout)
			err := feed.withBudget(parent, timeout, func(work context.Context) error {
				var data []byte
				if req.local >= 0 {
					if attachmentCommand(uint32(0x100+req.local)) != 0 {
						data = readAttachment(1)
					}
					if len(data) == 0 {
						res.label = "Could not open sticker on SD"
						return nil
					}
					if req.send {
						hash := sha256.Sum256(data)
						res.descriptor = whatsapp.FindStickerAudio(work, a.store, hash[:])
					}
				} else {
					hash := req.descriptor.GetFileSHA256()
					if req.archiveOnly && len(hash) == sha256.Size &&
						nativeStickerFavorite(0, unsafe.SliceData(hash), nil, 0) != 0 {
						return nil
					}
					if !req.send && !req.motionOnly && !req.archiveOnly {
						if cached, _ := a.store.StickerThumbnail(work, req.descriptor.GetFileSHA256()); len(cached) > 0 {
							res.preview = cached
							return nil
						}
					}
					var err error
					var source *waE2E.StickerMessage
					var sourceKey inbox.MediaKey
					if !req.archiveOnly {
						data = savedFavorite(hash)
					}
					if req.key.ID == "" && (len(data) == 0 || req.send && res.descriptor.GetAudioMessage() == nil) {
						source, sourceKey = whatsapp.FindStickerMessage(work, a.store, req.descriptor.GetFileSHA256())
						if req.send && res.descriptor.GetAudioMessage() == nil {
							if audio := whatsapp.FindStickerAudio(work, a.store, hash); audio.GetAudioMessage() != nil {
								res.descriptor = audio
							}
						}
						if source != nil {
							if req.send && res.descriptor.GetAudioMessage() == nil && source.GetAudioMessage() != nil {
								res.descriptor = source
							}
							if !req.send && !req.motionOnly && !req.archiveOnly {
								if cached, _ := a.store.CachedPreview(work, sourceKey); len(cached) > 0 {
									res.preview = cached
									return nil
								}
							}
						}
					}
					if !req.send && !req.motionOnly && req.key.ID != "" {
						if cached, _ := a.store.CachedPreview(work, req.key); len(cached) > 0 {
							res.preview = cached
							return nil
						}
					}
					if len(data) == 0 {
						data, err = whatsapp.DownloadSticker(work, c, a.store, req.key, req.descriptor)
					}
					if err != nil && source != nil && work.Err() == nil {
						data, err = whatsapp.DownloadSticker(work, c, a.store, sourceKey, source)
						if err == nil && req.send && res.descriptor.GetAudioMessage() == nil {
							res.descriptor = source
						}
					}
					if err != nil {
						return err
					}
				}
				cfg, format, configErr := image.DecodeConfig(bytes.NewReader(data))
				if configErr != nil || format != "webp" || cfg.Width > inbox.MaxPreviewSourceSide || cfg.Height > inbox.MaxPreviewSourceSide {
					clear(data)
					res.label = "Unsupported sticker format"
					fmt.Println("Sticker download: unsupported format or dimensions")
				} else if req.archiveOnly {
					if !saveFavoriteFile(req.descriptor.GetFileSHA256(), data) {
						fmt.Println("Favorite sticker could not be saved to SD")
					}
					clear(data)
				} else if req.send {
					if req.favorite {
						saveFavoriteFile(req.descriptor.GetFileSHA256(), data)
					}
					res.data = data
				} else {
					defer clear(data)
					if req.favorite {
						saveFavoriteFile(req.descriptor.GetFileSHA256(), data)
					}
					if !req.motionOnly {
						var err error
						res.preview, err = consolePreview(make([]byte, inbox.PreviewBytes), data, inbox.MaxPreviewSourceSide, true)
						if err != nil {
							res.label = "Could not show sticker"
							fmt.Printf("Sticker preview decode: %v\n", err)
						} else if req.descriptor != nil {
							_ = a.store.SaveStickerThumbnail(work, req.descriptor.GetFileSHA256(), res.preview, time.Now().UnixMilli())
						}
					}
					if req.animate {
						res.animationRead = true
						if whatsapp.IsAnimatedSticker(data) {
							var err error
							res.frames, err = inbox.DecodeStickerAnimationWithDecoder(work, data, 8, inbox.MaxPreviewSourceSide, decodeConsoleStickerFrame)
							if err != nil && work.Err() == nil {
								fmt.Printf("Gallery sticker animation: %v\n", err)
							}
						}
					}
				}
				return nil
			})
			stop()
			if err != nil && req.ctx.Err() == nil {
				var detail string
				res.label, detail = whatsapp.StickerDownloadStatus(err)
				fmt.Printf("Sticker download: %s (chat=%t, URL=%t, path=%t)\n", detail,
					req.key.ID != "", req.descriptor.GetURL() != "", req.descriptor.GetDirectPath() != "")
			}
			select {
			case a.stickerResults <- res:
			case <-req.ctx.Done():
				clear(res.data)
			case <-ctx.Done():
				clear(res.data)
				return
			}
		}
	}
}

func (a *attachments) stopPlayer() {
	attachmentCommand(8)
	a.playing, a.paused, a.progress = false, false, 0
}

func (a *attachments) replay(key inbox.MediaKey) bool {
	if a.loading || len(a.lastVoice) == 0 || a.lastVoiceKey != key {
		return false
	}
	a.stopPlayer()
	a.playTarget = key
	a.playing = voiceBegin(unsafe.SliceData(a.lastVoice), uint32(len(a.lastVoice))) != 0
	return a.playing
}

func (a *attachments) togglePlayer() {
	switch attachmentCommand(12) {
	case 1:
		a.paused = false
	case 2:
		a.paused = true
	default:
		a.playing, a.paused, a.progress = false, false, 0
	}
}

func (a *attachments) fileName() {
	var name [96]byte
	n := attachmentRead(3, &name[0], uint32(len(name)))
	a.label = string(name[:n])
	if a.mode == attachSound {
		data := readAttachment(1)
		a.seconds = whatsapp.SoundSeconds(data)
		clear(data)
		if a.seconds == 0 {
			a.label = "Could not open this file"
		} else {
			a.label = fmt.Sprintf("%s   %ds", a.label, a.seconds)
		}
	}
}

func (a *attachments) close() {
	a.stopStickerRequest()
	clear(a.stickerPreviews[:])
	attachmentCommand(7)
	nativeViewer(nil, 0, 0, 0)
	a.mode, a.label = attachClosed, ""
	a.playing, a.paused, a.progress = false, false, 0
	a.camera, a.cameraFront, a.cameraReady, a.cameraRunning = false, false, false, false
	clear(a.thumbnails[:])
}

func (a *attachments) recordDone() {
	a.seconds = attachmentCommand(6)
	a.mode = attachVoice
	a.label = fmt.Sprintf("0:%02d", a.seconds)
	if a.seconds == 0 {
		a.mode, a.label = attachClosed, "Recording unavailable"
	}
}

func (a *attachments) preview(ctx context.Context) bool {
	if !a.camera && attachmentCommand(16) != 0 {
		a.mode, a.label = attachPreview, ""
		return true
	}
	data := readAttachment(1)
	defer clear(data)
	image, err := decodeOriginalPhoto(ctx, data, 640*640)
	defer clear(image.Pixels)
	if err != nil || (!image.Displayed && (len(image.Pixels) == 0 ||
		nativeViewer(unsafe.SliceData(image.Pixels), uint32(len(image.Pixels)), uint32(image.Width), uint32(image.Height)) == 0)) {
		a.label = "Could not open this file"
		return false
	}
	a.mode, a.label = attachPreview, ""
	return true
}

func (a *attachments) openCamera(front bool) {
	nativeViewer(nil, 0, 0, 0)
	a.camera, a.cameraFront, a.cameraReady = true, front, false
	a.mode, a.label = attachCamera, "Starting camera..."
	command := uint32(4)
	if front {
		command = 11
	}
	a.cameraRunning = attachmentCommand(command) == 1
	if !a.cameraRunning {
		a.label = "Camera unavailable"
	}
}

func (a *attachments) action(ctx context.Context, action uint32, selected, caption string) string {
	if a.mode == attachClosed && action != 6 {
		if selected == "" || a.loading {
			return ""
		}
		a.chat, a.label = selected, ""
	}
	switch action {
	case 1:
		if selected != "" && !a.loading {
			a.mode, a.chat, a.label = attachMenu, selected, ""
		}
	case 2:
		a.camera = false
		a.kind = 1
		if attachmentCommand(1) == 0 {
			a.label = "No JPEGs on the SD card"
			break
		}
		a.mode = attachFiles
		a.fileName()
		a.loadThumbnails()
		a.preview(ctx)
	case 15:
		if a.mode != attachMenu {
			break
		}
		if attachmentCommand(15) == 0 {
			a.close()
			a.label = "No 3DS Sound recordings on SD"
			break
		}
		a.kind, a.mode, a.seconds = whatsapp.SoundAttachment, attachSound, 0
		a.fileName()
	case 10:
		a.camera = false
		a.kind, a.mode = 2, attachStickers
		a.stickerPage = 0
		var err error
		var conversation int
		a.favoriteCount, a.recentCount, conversation, err = whatsapp.StickerCounts(ctx, a.store, a.chat)
		a.stickerPoll = time.Now().Add(time.Second)
		// Scan pack folders only when SD is visible. Prefer the first
		// populated catalog when the phone didn't send a recent list.
		switch {
		case a.recentCount > 0:
			a.selectStickerSection(ctx, stickersRecent)
		case a.favoriteCount > 0:
			a.selectStickerSection(ctx, stickersFavorite)
		case conversation > 0:
			a.selectStickerSection(ctx, stickersChat)
			if a.stickerCount() == 0 {
				a.selectStickerSection(ctx, stickersSD)
			}
		default:
			a.selectStickerSection(ctx, stickersSD)
			if err != nil && a.localCount == 0 {
				a.label = "Could not open the sticker list"
			}
		}
	case 3:
		a.stopPlayer()
		clear(a.thumbnails[:])
		a.openCamera(false)
	case 12, 13:
		if !a.cameraRunning || a.cameraFront != (action == 13) {
			a.openCamera(action == 13)
		}
	case 14:
		if a.cameraReady {
			a.kind = 1
			a.cameraReady, a.cameraRunning = false, false
			if attachmentCommand(14) == 1 && a.preview(ctx) {
				break
			}
			nativeViewer(nil, 0, 0, 0)
			a.label = "Could not take photo"
		}
	case 4:
		a.stopPlayer()
		switch result := attachmentCommand(5); result {
		case 1:
			a.kind = 3
			a.mode, a.recordedAt, a.label = attachRecording, time.Now(), "0:00 / 0:15"
			a.recordedSeconds = 0
		case 0:
			a.label = "Not enough memory to record"
		case 2:
			a.label = "Could not open recording on SD"
		default:
			a.label = fmt.Sprintf("Microphone error (%08X)", result)
		}
	case 5:
		switch a.mode {
		case attachFiles:
			if !a.preview(ctx) {
				break
			}
			fallthrough
		case attachStickers:
			a.sendSticker(ctx, a.stickerFocus)
		case attachPreview, attachVoice, attachSound:
			if a.mode == attachSound && a.seconds == 0 {
				break
			}
			var data []byte
			if a.mode != attachVoice {
				data = readAttachment(1)
			}
			if a.mode == attachVoice && attachmentRead(2, nil, 0) == 0 || a.mode != attachVoice && len(data) == 0 {
				a.label = "Attachment unavailable"
				break
			}
			a.stopPlayer()
			if a.kind == 1 {
				if a.photoPending {
					clear(data)
					a.label = "Previous send still active"
					break
				}
				thumbnail := readAttachment(7)
				a.close()
				a.photoPending, a.photoFailed = true, false
				a.photoChat, a.photoCaption, a.photoStamp = a.chat, caption, serverNow(time.Now())
				a.jobs <- attachmentJob{chat: a.chat, caption: caption, data: data, thumbnail: thumbnail, kind: 1,
					photo: true, deadline: time.Now().Add(3 * time.Minute)}
				a.label = "Sending photo..."
				break
			}
			a.previous, a.mode, a.label = a.mode, attachSending, "Sending..."
			a.jobs <- attachmentJob{chat: a.chat, caption: caption, data: data, kind: a.kind, seconds: a.seconds}
		case attachRecording:
			a.recordDone()
		}
	case 16, 17, 18, 19:
		if a.mode == attachStickers && a.stickersOnPage() > 0 {
			delta := [...]int{-1, 1, -3, 3}
			a.stickerFocus = min(max(a.stickerFocus+delta[action-16], 0), a.stickersOnPage()-1)
			a.queueStickerPreview()
		}
	case 20, 21, 22, 23, 24, 25:
		if a.mode == attachStickers {
			a.sendSticker(ctx, int(action-20))
		}
	case 26, 27, 28, 29:
		if a.mode == attachStickers {
			sections := [...]uint8{stickersRecent, stickersFavorite, stickersChat, stickersSD}
			a.selectStickerSection(ctx, sections[action-26])
		}
	case 6:
		if a.mode != attachSending {
			a.close()
		}
	case 7, 8:
		if a.mode == attachStickers {
			delta := 1
			if action == 8 {
				delta = -1
			}
			a.openStickerPage(ctx, a.stickerPage+delta)
			fmt.Printf("Sticker catalog page: section=%d page=%d entries=%d\n", a.stickerSection, a.stickerPage+1, a.stickerCount())
			break
		}
		if a.camera {
			a.openCamera(a.cameraFront)
			break
		}
		if action == 7 {
			attachmentCommand(2)
		} else {
			attachmentCommand(3)
		}
		a.fileName()
		if a.mode == attachSound {
			break
		}
		nativeViewer(nil, 0, 0, 0)
		if a.kind == 1 {
			a.mode = attachFiles
			a.stepThumbnails(action == 7)
		}
		a.preview(ctx)
	case 9:
		if a.playing {
			a.togglePlayer()
		} else if a.mode == attachVoice {
			data := readAttachment(2)
			a.playing = len(data) > 0 && voiceBegin(unsafe.SliceData(data), uint32(len(data))) != 0
			clear(data)
			if !a.playing {
				a.label = "Audio playback unavailable"
			}
		}
	case 11:
		a.close()
		var draft [inbox.ViewDraft]byte
		n := compose(&draft[0], uint32(len(draft)))
		if n > 0 && n < int32(len(draft)) {
			return string(draft[:n])
		}
	}
	return ""
}

func (a *attachments) tick() (string, bool) {
	if a.stickerSendPending && a.stickerCtx.Err() != nil {
		a.openStickerPage(a.stickerParent, a.stickerPage)
		a.label = "Sticker took too long to open"
		return "", true
	}
	if a.stickerUpload != 0 && !time.Now().Before(a.stickerDeadline) {
		a.stickerUpload = 0
		a.close()
		return "Send timed out. Check the chat.", true
	}
	if a.mode == attachRecording {
		attachmentCommand(10)
		elapsed := int(time.Since(a.recordedAt) / time.Second)
		if elapsed >= 15 {
			a.recordDone()
			return "", true
		}
		if elapsed != a.recordedSeconds {
			a.recordedSeconds = elapsed
			a.label = fmt.Sprintf("0:%02d / 0:15", elapsed)
			return "", true
		}
	}
	if a.mode == attachCamera && a.cameraRunning {
		switch attachmentCommand(13) {
		case 0:
			nativeViewer(nil, 0, 0, 0)
			a.cameraRunning, a.cameraReady = false, false
			a.label = "Preview stopped"
			return "", true
		case 2:
			if !a.cameraReady {
				a.cameraReady = true
				a.label = ""
				return "", true
			}
		}
	}
	if a.playing {
		progress := voiceTick()
		if progress == 0 {
			a.playing, a.paused, a.progress = false, false, 0
			return "", true
		}
		percent := uint8(progress - 1)
		if a.progress/5 != percent/5 {
			a.progress = percent
			return "", true
		}
	}
	select {
	case res := <-a.stickerResults:
		if res.ctx != a.stickerCtx || a.mode != attachStickers {
			clear(res.data)
			return "", false
		}
		a.stickerLoading = false
		if res.archiveOnly {
			a.queueStickerPreview()
			return "", false
		}
		if res.send {
			a.stickerSendPending = false
			if len(res.data) == 0 {
				a.openStickerPage(a.stickerParent, a.stickerPage)
				a.label = res.label
				return "", true
			}
			a.stopStickerRequest()
			a.stopPlayer()
			a.previous, a.mode, a.label = attachStickers, attachSending, "Sending..."
			a.stickerAttempt++
			a.stickerUpload = a.stickerAttempt
			a.stickerDeadline = time.Now().Add(65 * time.Second)
			select {
			case a.jobs <- attachmentJob{chat: a.chat, data: res.data, kind: 2, sticker: res.descriptor,
				attempt: a.stickerUpload, deadline: a.stickerDeadline}:
			default:
				clear(res.data)
				a.stickerUpload = 0
				a.mode = attachStickers
				a.openStickerPage(a.stickerParent, a.stickerPage)
				a.label = "Previous send still active"
			}
		} else {
			if !res.motionOnly {
				a.stickerPreviews[res.slot] = res.preview
				if len(res.preview) == 0 {
					a.stickerUnavailable |= 1 << res.slot
				}
			}
			if len(res.frames) > 1 && res.slot == a.stickerFocus {
				a.stickerMotion = &stickerPlayback{frames: res.frames, slot: res.slot, next: time.Now().Add(res.frames[0].Delay)}
				fmt.Printf("Gallery sticker animation ready: frames=%d\n", len(res.frames))
			} else if len(res.frames) == 0 && (res.motionOnly || res.animationRead) {
				a.stickerNoAnimation[res.slot] = true
			}
			a.queueStickerPreview()
			if res.label != "" && a.stickerNext >= a.stickersOnPage() {
				for _, preview := range a.stickerPreviews {
					if len(preview) > 0 {
						return "", true
					}
				}
				a.label = res.label
			}
		}
		return "", true
	case result := <-a.results:
		if result.photo {
			a.photoPending = false
			switch {
			case result.err == nil:
				return "Photo sent", true
			case errors.Is(result.err, whatsapp.ErrLocalAfterSend):
				return "Sent. Could not save on this 3DS.", true
			}
			fmt.Printf("Photo send: %v\n", result.err)
			a.photoFailed = true
			return "Could not send photo. Try again.", true
		}
		if result.attempt != 0 {
			if result.attempt != a.stickerUpload {
				clear(result.data)
				return "", false
			}
			a.stickerUpload = 0
		}
		if a.loading {
			a.loading = false
			if len(result.data) > 0 {
				a.playing = voiceBegin(unsafe.SliceData(result.data), uint32(len(result.data))) != 0
			}
			clear(a.lastVoice)
			a.lastVoice = nil
			if a.playing && len(result.data) <= 128<<10 {
				a.lastVoice, a.lastVoiceKey = result.data, a.playTarget
			} else {
				clear(result.data)
			}
			if a.playing {
				return "", true
			}
			return "Could not play voice message", true
		}
		if result.err != nil && !errors.Is(result.err, whatsapp.ErrLocalAfterSend) {
			a.mode, a.label = a.previous, "Send failed. Try again."
			if a.mode == attachStickers {
				a.openStickerPage(a.stickerParent, a.stickerPage)
				a.label = "Sticker send failed"
				if errors.Is(result.err, whatsapp.ErrStickerAudioUnavailable) {
					a.label = "Sticker audio unavailable"
				} else if errors.Is(result.err, context.DeadlineExceeded) {
					a.label = "Send timed out. Check the chat."
				}
			}
			clear(result.data)
			return "", true
		}
		a.close()
		return "", true
	default:
		return "", false
	}
}
