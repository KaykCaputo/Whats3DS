//go:build wasip1

package main

import (
	"context"
	"unsafe"

	"whats3ds/internal/inbox"
)

//go:wasmimport ctr viewer
func nativeViewer(pixels *byte, size, width, height uint32) uint32

type viewerRequest struct {
	ctx context.Context
	key inbox.MediaKey
}

type viewerResult struct {
	ctx   context.Context
	image inbox.ViewerImage
	err   error
}

type photoViewer struct {
	target inbox.MediaKey
	ctx    context.Context
	cancel context.CancelFunc
	queued bool
	status string
}

func (v *photoViewer) open(parent context.Context, key inbox.MediaKey) {
	v.ctx, v.cancel = context.WithCancel(parent)
	v.target = key
	v.status = "Loading photo..."
}

func (v *photoViewer) close() {
	if v.ctx == nil {
		return
	}
	v.cancel()
	nativeViewer(nil, 0, 0, 0)
	*v = photoViewer{}
}

func (v *photoViewer) receive(result viewerResult) {
	pixels := result.image.Pixels
	defer clear(pixels)
	if v.ctx != result.ctx {
		return
	}
	if result.err != nil || len(pixels) == 0 {
		v.status = "No original or preview available"
		return
	}
	if nativeViewer(unsafe.SliceData(pixels), uint32(len(pixels)), uint32(result.image.Width), uint32(result.image.Height)) == 0 {
		v.status = "Display memory unavailable"
	} else if result.image.Preview {
		v.status = "Preview only. Original unavailable."
	} else {
		v.status = ""
	}
}
