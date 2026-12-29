package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"

	"whats3ds/internal/inbox"
)

const VideoMax = 8 << 20

var ErrVideoTooLarge = errors.New("video exceeds download limit")
var ErrInvalidVideo = errors.New("invalid video")

func VideoExceedsScreen(raw []byte, enhanced bool) bool {
	var v waE2E.VideoMessage
	if proto.Unmarshal(raw, &v) != nil || v.GetWidth() == 0 || v.GetHeight() == 0 || v.GetFileLength() > VideoMax || v.GetViewOnce() {
		return false
	}
	longer, shorter := uint32(432), uint32(256)
	if enhanced {
		longer, shorter = 864, 496
	}
	return max(v.GetWidth(), v.GetHeight()) > longer || min(v.GetWidth(), v.GetHeight()) > shorter
}

func DownloadVideoToFile(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, file whatsmeow.File) (result error) {
	start, stage, renewed := time.Now(), "metadata", false
	defer func() {
		fmt.Printf("Video download: stage=%s ok=%t canceled=%t renewed=%t ms=%d\n", stage, result == nil, ctx.Err() != nil, renewed, time.Since(start).Milliseconds())
	}()
	raw, outgoing, sender, err := s.MediaDescriptor(ctx, key, inbox.VideoKind)
	if err != nil {
		return err
	}
	var v waE2E.VideoMessage
	if proto.Unmarshal(raw, &v) != nil || v.GetViewOnce() || len(v.MediaKey) != 32 || len(v.FileSHA256) != 32 || len(v.FileEncSHA256) != 32 {
		return ErrInvalidVideo
	}
	if v.GetFileLength() > VideoMax {
		return ErrVideoTooLarge
	}
	ctx = context.WithValue(ctx, mediaBudgetKey{}, VideoMax)
	stage = "transfer"
	err = downloadVerifiedFile(ctx, c, &v, file)
	if photoSourceMissing(err) && ctx.Err() == nil && c.IsLoggedIn() && c.IsConnected() {
		stage = "renew"
		if path := renewedMediaPath(ctx, c, key, v.MediaKey, outgoing, sender); path != "" {
			renewed, stage = true, "retry"
			v.DirectPath, v.URL = &path, nil
			if err = file.Truncate(0); err != nil {
				return err
			}
			if _, err = file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			err = downloadVerifiedFile(ctx, c, &v, file)
		}
	}
	if errors.Is(err, whatsmeow.ErrInvalidMediaSHA256) || errors.Is(err, whatsmeow.ErrInvalidMediaEncSHA256) || errors.Is(err, whatsmeow.ErrInvalidMediaHMAC) {
		stage = "verification"
	}
	if errors.Is(err, errMediaBudget) {
		return ErrVideoTooLarge
	}
	if err != nil {
		return err
	}
	stage = "size"
	stat, err := file.Stat()
	if err != nil {
		return err
	}
	if stat.Size() > VideoMax {
		return ErrVideoTooLarge
	}
	var header [12]byte
	if v.GetFileLength() != 0 && uint64(stat.Size()) != v.GetFileLength() || stat.Size() < 12 {
		return ErrInvalidVideo
	}
	stage = "header"
	if _, err = file.ReadAt(header[:], 0); err != nil {
		return err
	}
	if string(header[4:8]) != "ftyp" {
		return ErrInvalidVideo
	}
	stage = "verified"
	return ctx.Err()
}
