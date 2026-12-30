//go:build wasip1

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"whats3ds/internal/inbox"
	"whats3ds/internal/whatsapp"
)

func TestStressMediaQueueWithCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	h := &historyFeed{budget: make(chan struct{}, 1)}
	release, err := h.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var active, completed atomic.Int32
	const workers = 64
	done := make(chan error, workers)
	for i := range workers {
		job, stop := context.WithCancel(ctx)
		if i%2 == 0 {
			stop()
		}
		go func() {
			defer stop()
			done <- h.withBudget(job, time.Second, func(context.Context) error {
				if job.Err() != nil {
					return errors.New("cancelled job entered the media budget")
				}
				current := active.Add(1)
				defer active.Add(-1)
				if current != 1 {
					return errors.New("media jobs overlapped")
				}
				time.Sleep(time.Millisecond)
				completed.Add(1)
				return nil
			})
		}()
	}
	release()
	var cancelled int
	for range workers {
		select {
		case err := <-done:
			if errors.Is(err, context.Canceled) {
				cancelled++
			} else if err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if completed.Load() != workers/2 || cancelled != workers/2 || len(h.budget) != 0 {
		t.Fatalf("completed=%d cancelled=%d reserved=%d", completed.Load(), cancelled, len(h.budget))
	}
}

type stressReleaseTransport struct {
	status int
	body   string
}

func (r stressReleaseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: r.status, Body: io.NopCloser(strings.NewReader(r.body))}, nil
}

func TestStressReconnectAndUpdateChecks(t *testing.T) {
	// Simulate an installed release even when testing an unversioned binary.
	previous := appVersion
	appVersion = "1.0.0"
	t.Cleanup(func() { appVersion = previous })

	const name = "whats3ds.cia"
	const version = "v99.0.0"
	for i := range 48 {
		calls := 0
		_, err := retryConsoleTLS(t.Context(), func(context.Context) (net.Conn, error) {
			calls++
			if calls == 1 {
				return nil, tlsMemory
			}
			return nil, nil
		})
		if err != nil || calls != 2 {
			t.Fatalf("reconnect %d took %d attempts: %v", i, calls, err)
		}
		var response stressReleaseTransport
		switch i % 4 {
		case 0:
			response = stressReleaseTransport{200, `{"tag_name":"v0.0.0","assets":[]}`}
		case 1:
			response = stressReleaseTransport{503, `{}`}
		case 2:
			response = stressReleaseTransport{200, `{"tag_name":"v99.0.0","assets":[{"name":"whats3ds.cia","size":20,"browser_download_url":"https://invalid.example/whats3ds.cia","digest":"sha256:abcd"}]}`}
		case 3:
			response = stressReleaseTransport{200, `{"tag_name":"v99.0.0","assets":[{"name":"whats3ds.cia","size":20,"browser_download_url":"` + releaseRepo + `/releases/download/v99.0.0/whats3ds.cia","digest":"sha256:abcd"}]}`}
		}
		asset, err := checkUpdate(t.Context(), &http.Client{Transport: response}, name)
		wantErr := i%4 == 1 || i%4 == 2
		if (err != nil) != wantErr || (asset.Tag == version) != (i%4 == 3) {
			t.Fatalf("check %d: tag=%q err=%v", i, asset.Tag, err)
		}
	}
}

func TestStressMockedHardware(t *testing.T) {
	if os.Getenv("WHATS3DS_TEST_HARDWARE") != "1" {
		t.Skip("run with make test-stress for mocked console services")
	}
	const chat = "123@s.whatsapp.net"
	ctx := t.Context()
	var a attachments
	a.jobs = make(chan attachmentJob, 1)
	a.results = make(chan attachmentResult, 1)
	a.stickerResults = make(chan stickerResult, 1)
	a.stickerJobs = make(chan stickerRequest, 1)
	action := func(code uint32) { a.action(ctx, code, chat, "caption") }
	checkJob := func(kind int, seconds uint32) {
		t.Helper()
		select {
		case job := <-a.jobs:
			if job.kind != kind || (kind == 3 || kind == whatsapp.SoundAttachment) && job.seconds != seconds || job.chat != chat || (len(job.data) != 0) != (kind != 3) {
				t.Fatalf("queued wrong attachment: kind=%d seconds=%d eligible=%t", job.kind, job.seconds, len(job.data) > 0)
			}
			clear(job.data)
		default:
			t.Fatal("attachment did not enter the send queue")
		}
		if kind == 1 {
			if a.mode != attachClosed || !a.photoPending {
				t.Fatal("the photo upload kept the chat busy")
			}
			a.results <- attachmentResult{photo: true}
			if message, changed := a.tick(); !changed || message != "Photo sent" || a.photoPending {
				t.Fatalf("photo result = %q, %v", message, changed)
			}
		}
		if kind != 2 {
			a.close()
		}
	}
	action(1)
	action(15)
	if a.mode != attachSound || a.label != "01/V13303.m4a   2s" {
		t.Fatalf("sound picker mode %d, label %q", a.mode, a.label)
	}
	action(7)
	action(5)
	if a.mode != attachSound || len(a.jobs) != 0 {
		t.Fatal("invalid file entered send queue")
	}
	action(8)
	action(5)
	checkJob(whatsapp.SoundAttachment, 2)
	action(1)
	action(15)
	action(6)
	if a.mode != attachClosed || len(a.jobs) != 0 {
		t.Fatal("cancel did not close sound picker")
	}
	for range 48 {
		action(3)
		a.tick()
		if a.mode != attachCamera || !a.cameraReady {
			t.Fatal("rear camera did not start")
		}
		a.tick()
		if a.cameraRunning {
			t.Fatal("camera loss did not stop the capture")
		}
		action(13)
		a.tick()
		if !a.cameraFront || !a.cameraReady {
			t.Fatal("front camera did not recover")
		}
		action(14)
		action(5)
		checkJob(1, 0)

		action(2)
		for _, thumbnail := range a.thumbnails {
			if len(thumbnail) != inbox.PreviewBytes {
				t.Fatal("gallery thumbnail did not load")
			}
		}
		action(7)
		action(5)
		checkJob(1, 0)

		action(4)
		if a.mode != attachRecording {
			t.Fatal("microphone did not start")
		}
		a.recordedAt = time.Now().Add(-16 * time.Second)
		a.tick()
		action(9)
		a.tick()
		if !a.playing || a.progress != 50 {
			t.Fatal("recording playback did not report progress")
		}
		action(9)
		if !a.paused {
			t.Fatal("recording playback did not pause")
		}
		action(5)
		// The upload worker reads the recording a chunk at a time from native memory.
		var recording recordedVoice
		var first, second [2]byte
		if _, err := io.ReadFull(&recording, first[:]); err != nil || string(first[:]) != "Og" {
			t.Fatalf("first Opus chunk: %q, %v", first, err)
		}
		if _, err := io.ReadFull(&recording, second[:]); err != nil || string(second[:]) != "gS" {
			t.Fatalf("second Opus chunk: %q, %v", second, err)
		}
		if n, err := recording.Read(first[:]); n != 0 || err != io.EOF {
			t.Fatalf("Opus reader after end: %d, %v", n, err)
		}
		checkJob(3, 15)

		a.mode, a.kind, a.chat = attachStickers, 2, chat
		a.seconds = 0
		a.favoriteCount, a.recentCount, a.localCount = 0, 0, 8
		a.openStickerPage(ctx, 0)
		if a.stickersOnPage() != 6 {
			t.Fatal("first sticker page is not full")
		}
		oldPage := <-a.stickerJobs
		action(7)
		firstPreview := <-a.stickerJobs
		if a.stickersOnPage() != 2 || firstPreview.local != 6 || oldPage.ctx.Err() == nil {
			t.Fatal("next page did not replace the first page's requests")
		}
		action(21)
		selected := <-a.stickerJobs
		if !selected.send || selected.local != 7 || firstPreview.ctx.Err() == nil || len(a.jobs) != 0 {
			t.Fatal("tap did not prioritize the exact sticker")
		}
		a.stickerResults <- stickerResult{ctx: selected.ctx, slot: selected.slot, send: true, data: []byte("selected sticker")}
		if _, changed := a.tick(); !changed || a.mode != attachSending {
			t.Fatal("tap did not send the sticker once loaded")
		}
		checkJob(2, 0)
		attempt := a.stickerUpload
		a.stickerDeadline = time.Now().Add(-time.Second)
		if message, changed := a.tick(); !changed || message == "" || a.mode != attachClosed {
			t.Fatal("timed out sticker send left the gallery stuck")
		}
		a.results <- attachmentResult{attempt: attempt}
		if _, changed := a.tick(); changed {
			t.Fatal("late sticker send result changed the current screen")
		}

		var viewer photoViewer
		key := inbox.MediaKey{JID: chat, ID: "media"}
		viewer.open(ctx, key, inbox.ViewerImage{})
		work := viewer.ctx
		viewer.close()
		if viewer.ctx != nil || !errors.Is(work.Err(), context.Canceled) {
			t.Fatal("viewer close did not cancel pending media")
		}
		viewer.open(ctx, key, inbox.ViewerImage{})
		viewer.video, viewer.state = true, videoLoading
		viewer.receive(viewerResult{ctx: work})
		if viewer.canSave() || viewer.state != videoLoading {
			t.Fatal("stale video became playable")
		}
		viewer.receive(viewerResult{ctx: viewer.ctx})
		if !viewer.canSave() || viewer.state != videoPlaying {
			t.Fatal("verified video did not start")
		}
		if !viewer.playback(true) || viewer.state != videoPaused {
			t.Fatal("video did not pause")
		}
		if saveVideo(viewer.ctx) != "Saved to /3ds/whats3ds/videos" {
			t.Fatal("video save failed")
		}
		viewer.close()
		if videoFile(videoPoll) != 0 {
			t.Fatal("video remained open")
		}
		viewer.open(ctx, key, inbox.ViewerImage{})
		viewer.video, viewer.state = true, videoLoading
		viewer.receive(viewerResult{ctx: viewer.ctx, err: whatsapp.ErrInvalidVideo})
		if viewer.canSave() || viewer.verified {
			t.Fatal("unverified video could be exported")
		}
		if !viewer.playback(true) || viewer.queued || viewer.finished || viewer.state != videoLoading || viewer.canSave() {
			t.Fatal("failed video could not be downloaded again")
		}
		viewer.receive(viewerResult{ctx: viewer.ctx})
		if !viewer.canSave() || viewer.state != videoPlaying {
			t.Fatal("retry did not start verified video")
		}
		viewer.close()
	}
}

type stressUpdateBody []byte

func (body stressUpdateBody) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body))}, nil
}

func TestStressMockedUpdateWrites(t *testing.T) {
	if os.Getenv("WHATS3DS_TEST_HARDWARE") != "1" {
		t.Skip("run with make test-stress for mocked SD writes")
	}
	payload := bytes.Repeat([]byte{0x3d}, 192<<10)
	checksum := sha256.Sum256(payload)
	asset := updateAsset{URL: "https://example.invalid/whats3ds.cia", Size: int64(len(payload)), Digest: fmt.Sprintf("sha256:%x", checksum)}
	for i := range 32 {
		response := bytes.Clone(payload)
		if i%2 == 1 {
			response[len(response)-1] ^= 1
		}
		client := &http.Client{Transport: stressUpdateBody(response)}
		if err := downloadUpdate(t.Context(), client, asset); (err != nil) != (i%2 == 1) {
			t.Fatalf("update %d verification returned %v", i, err)
		}
	}
}
