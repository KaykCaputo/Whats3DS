//go:build wasip1

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"time"
	"unsafe"

	"go.mau.fi/whatsmeow"

	"whats3ds/internal/inbox"
	"whats3ds/internal/whatsapp"
)

//go:wasmimport ctr mediafile
func nativeMediaFile(op uint32, data *byte, size, offset uint32) uint32

const (
	mediaOpen uint32 = iota
	mediaRead
	mediaWrite
	mediaTruncate
	mediaDiscard
	mediaDisplayPhoto uint32 = 9
	mediaThumbnail    uint32 = 10
)

const mediaFileLimit = (8 << 20) + 64

type mediaFile struct {
	ctx       context.Context
	history   bool
	video     bool
	pos, size int64
}

const historyFileFlag = 0x100

func (f *mediaFile) operation(op uint32, p *byte, size, off uint32) uint32 {
	if f.video {
		op |= videoFileFlag
	}
	if f.history {
		op |= historyFileFlag
	}
	return nativeMediaFile(op, p, size, off)
}

func openHistoryFile(ctx context.Context) (whatsmeow.File, func(), error) {
	f := &mediaFile{ctx: ctx, history: true}
	if f.operation(mediaOpen, nil, 0, 0) != 0 {
		return nil, nil, errors.New("could not open history file on SD")
	}
	return f, func() { f.operation(mediaDiscard, nil, 0, 0) }, nil
}

func (f *mediaFile) transfer(op uint32, p []byte, off int64) (int, error) {
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	limit := int64(mediaFileLimit)
	if f.history {
		limit = (3 << 20) + 64
	}
	if op == mediaRead && off >= f.size && len(p) > 0 {
		return 0, io.EOF
	}
	if off < 0 || off > limit || op == mediaWrite && int64(len(p)) > limit-off {
		return 0, errors.New("temporary media file exceeds its size limit")
	}
	if len(p) == 0 {
		return 0, nil
	}
	n := f.operation(op, unsafe.SliceData(p), uint32(min(int64(len(p)), limit-off)), uint32(off))
	if n > uint32(len(p)) {
		return 0, errors.New("SD card I/O failed")
	}
	if op == mediaWrite {
		f.size = max(f.size, off+int64(n))
		if int(n) < len(p) {
			return int(n), io.ErrShortWrite
		}
	} else if int(n) < len(p) {
		return int(n), io.EOF
	}
	return int(n), nil
}

func (f *mediaFile) ReadAt(p []byte, off int64) (int, error) {
	return f.transfer(mediaRead, p, off)
}

func (f *mediaFile) WriteAt(p []byte, off int64) (int, error) {
	return f.transfer(mediaWrite, p, off)
}

func (f *mediaFile) Read(p []byte) (int, error) {
	n, err := f.ReadAt(p, f.pos)
	f.pos += int64(n)
	return n, err
}

func (f *mediaFile) Write(p []byte) (int, error) {
	n, err := f.WriteAt(p, f.pos)
	f.pos += int64(n)
	return n, err
}

func (f *mediaFile) Seek(off int64, whence int) (int64, error) {
	var base int64
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		base = f.pos
	case io.SeekEnd:
		base = f.size
	default:
		return f.pos, os.ErrInvalid
	}
	if off < -base || off > mediaFileLimit-base {
		return f.pos, os.ErrInvalid
	}
	f.pos = base + off
	return f.pos, nil
}

func (f *mediaFile) Truncate(size int64) error {
	if size < 0 || size > mediaFileLimit || f.operation(mediaTruncate, nil, uint32(size), 0) != 0 {
		return os.ErrInvalid
	}
	f.size = size
	return nil
}

func (f *mediaFile) Stat() (os.FileInfo, error) { return mediaFileInfo(f.size), nil }

type mediaFileInfo int64

func (f mediaFileInfo) Size() int64      { return int64(f) }
func (mediaFileInfo) Name() string       { return "media.tmp" }
func (mediaFileInfo) Mode() os.FileMode  { return 0600 }
func (mediaFileInfo) ModTime() time.Time { return time.Time{} }
func (mediaFileInfo) IsDir() bool        { return false }
func (mediaFileInfo) Sys() any           { return nil }

func downloadConsoleThumbnail(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey, dst []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if nativeMediaFile(mediaOpen, nil, 0, 0) != 0 {
		return errors.New("could not open photo on SD")
	}
	defer nativeMediaFile(mediaDiscard, nil, 0, 0)
	if err := whatsapp.DownloadPhotoToFile(ctx, c, s, key, &mediaFile{ctx: ctx}); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if nativeMediaFile(mediaThumbnail, unsafe.SliceData(dst), uint32(len(dst)), 0) == 0 {
		return whatsapp.ErrPhotoDecode
	}
	return nil
}
