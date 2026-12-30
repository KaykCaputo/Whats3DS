//go:build wasip1

package main

import (
	"context"
	"errors"
	"time"

	"go.mau.fi/whatsmeow"
	"whats3ds/internal/inbox"
	"whats3ds/internal/whatsapp"
)

const (
	videoFileFlag   = 0x200
	videoFinish     = 5
	videoCopy       = 6
	videoCancelCopy = 7
)

func videoFile(op uint32) uint32 {
	return nativeMediaFile(videoFileFlag|op, nil, 0, 0)
}

func downloadVideo(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if videoFile(mediaOpen) != 0 {
		return errors.New("open temporary video")
	}
	err := whatsapp.DownloadVideoToFile(ctx, c, s, key, &mediaFile{ctx: ctx, video: true})
	if err == nil && videoFile(videoFinish) == 0 {
		return nil
	}
	videoFile(mediaDiscard)
	if err != nil {
		return err
	}
	return errors.New("close temporary video")
}

func saveVideo(ctx context.Context) string {
	for ctx.Err() == nil {
		switch videoFile(videoCopy) {
		case 0:
			return "Saved to /3ds/whats3ds/videos"
		case 1:
			time.Sleep(time.Millisecond)
		default:
			return "Could not save video to SD"
		}
	}
	videoFile(videoCancelCopy)
	return "Save cancelled"
}

const (
	videoPoll   = 8
	videoStart  = 9
	videoToggle = 10
	videoAction = 0x20000000
)

const (
	videoPlaying uint8 = iota + 1
	videoPaused
	videoEnded
	videoUnsupported
	videoLoading
	videoResolution
	videoCodec
	videoMemory
	videoInvalid
)

func (v *photoViewer) canSave() bool {
	return v.finished && !v.saving && (!v.video || v.verified)
}

func (v *photoViewer) playback(toggle bool) bool {
	if v.video && toggle && v.finished && !v.verified && !v.saving && v.ctx.Err() == nil {
		v.finished, v.queued = false, false
		v.state, v.status = videoLoading, "Downloading video..."
		return true
	}
	if !v.video || !v.verified {
		return false
	}
	op := uint32(videoPoll)
	if toggle {
		switch v.state {
		case videoPlaying, videoPaused:
			op = videoToggle
		default:
			op = videoStart
		}
	}
	state := uint8(videoFile(op))
	if state == 0 {
		state = videoUnsupported
	}
	if state == v.state {
		return false
	}
	v.state = state
	if !v.saving {
		switch state {
		case videoPlaying, videoPaused, videoEnded:
			v.status = ""
		case videoResolution:
			v.status = "Video exceeds decoder limits"
		case videoCodec:
			v.status = "Unsupported video format"
		case videoMemory:
			v.status = "Not enough memory for video"
		case videoInvalid:
			v.status = "Invalid video file"
		case videoUnsupported:
			v.status = "Can't play. Save to SD."
		}
	}
	return true
}

func videoError(err error) string {
	switch {
	case errors.Is(err, whatsapp.ErrVideoTooLarge):
		return "Video exceeds 8 MiB"
	case errors.Is(err, whatsapp.ErrInvalidVideo):
		return "Invalid video file"
	case errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410), errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404), errors.Is(err, whatsmeow.ErrNoURLPresent):
		return "Video unavailable. Ask for a resend."
	default:
		return photoStatus(err, false)
	}
}
