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
