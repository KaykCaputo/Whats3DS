//go:build wasip1

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"
)

// Build scripts set the version for both release formats.
var appVersion = "dev"

const releaseRepo = "https://github.com/KaykCaputo/Whats3DS"
const maxUpdateSize = 96 << 20

//go:wasmimport ctr updatemode
func updateMode() uint32

//go:wasmimport ctr updateopen
func updateOpen() uint32

//go:wasmimport ctr updatewrite
func updateWrite(data *byte, count uint32) uint32

//go:wasmimport ctr updateclose
func updateClose(verified uint32) uint32

//go:wasmimport ctr updatescreen
func updateScreen(stage uint32, message *byte, length uint32)

//go:wasmimport ctr updatechoice
func updateChoice() uint32

const (
	updateLeave uint32 = iota
	updateChecking
	updateOffer
	updateDownloading
	updateFailed
	updateInstalling
)

const (
	updateAccept = 1
	updateSkip   = 2
)

const updateCheckInterval = 6 * time.Hour

type updateAsset struct {
	Name   string
	Tag    string `json:"-"`
	Size   int64
	Digest string
	URL    string `json:"browser_download_url"`
}

type updateCheck struct {
	asset   updateAsset
	err     error
	pending bool
}

func (check updateCheck) status() string {
	switch {
	case check.pending:
		return "Checking for updates..."
	case check.err != nil:
		return "Could not check for updates"
	case check.asset.Name != "":
		return "Update available"
	default:
		return "You're up to date"
	}
}

func updatePackageName() string {
	switch updateMode() {
	case 1:
		return "whats3ds.3dsx"
	case 2:
		return "whats3ds.cia"
	default:
		return ""
	}
}

func showUpdateScreen(stage uint32, message string) {
	updateScreen(stage, unsafe.StringData(message), uint32(len(message)))
}

func startupUpdate(ctx context.Context, client *http.Client, filename string) (check updateCheck, installing bool) {
	if filename == "" {
		return updateCheck{}, false
	}
	defer func() {
		if !installing {
			showUpdateScreen(updateLeave, "")
		}
	}()
	showUpdateScreen(updateChecking, "")
	work, stop := context.WithTimeout(ctx, 8*time.Second)
	check.asset, check.err = checkUpdate(work, client, filename)
	stop()
	if check.err != nil {
		fmt.Printf("Startup update check: %v\n", check.err)
	}
	if check.asset.Name == "" {
		return check, false
	}

	showUpdateScreen(updateOffer, fmt.Sprintf("v%s  >  %s", appVersion, check.asset.Tag))
	for ctx.Err() == nil {
		switch updateChoice() {
		case updateAccept:
			if err := downloadStartupUpdate(ctx, client, check.asset); err == nil {
				showUpdateScreen(updateInstalling, "")
				return check, true
			} else if errors.Is(err, context.Canceled) {
				return check, false
			} else {
				fmt.Printf("Startup update download: %v\n", err)
				showUpdateScreen(updateFailed, "")
			}
		case updateSkip:
			return check, false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return check, false
}

func downloadStartupUpdate(ctx context.Context, client *http.Client, asset updateAsset) error {
	showUpdateScreen(updateDownloading, asset.Tag)
	work, stop := context.WithTimeout(ctx, 10*time.Minute)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- downloadUpdate(work, client, asset) }()
	for {
		select {
		case err := <-done:
			return err
		default:
		}
		if updateChoice() == updateSkip {
			stop()
			// Finish the transfer cleanup before reusing the native TLS slots.
			// If completion won the race, discard the staged package as well.
			<-done
			discardUpdate()
			return context.Canceled
		}
		time.Sleep(20 * time.Millisecond)
	}
}

//go:wasmimport ctr updatediscard
func discardUpdate()

type updateRelease struct {
	Tag    string `json:"tag_name"`
	Assets []updateAsset
}

func versionParts(tag string) []int {
	var result []int
	for part := range strings.SplitSeq(strings.TrimPrefix(tag, "v"), ".") {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || strconv.Itoa(n) != part {
			return nil
		}
		result = append(result, n)
		if len(result) > 3 {
			return nil
		}
	}
	if len(result) != 3 {
		return nil
	}
	return result
}

func checkUpdate(ctx context.Context, client *http.Client, name string) (updateAsset, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/KaykCaputo/Whats3DS/releases/latest", nil)
	if err != nil {
		return updateAsset{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := client.Do(req)
	if err != nil {
		return updateAsset{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return updateAsset{}, fmt.Errorf("check GitHub release: HTTP %d", res.StatusCode)
	}
	var release updateRelease
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&release); err != nil {
		return updateAsset{}, fmt.Errorf("read release metadata: %w", err)
	}
	latest, installed := versionParts(release.Tag), versionParts(appVersion)
	if latest == nil || installed == nil || slices.Compare(latest, installed) <= 0 {
		return updateAsset{}, nil
	}
	for _, asset := range release.Assets {
		if asset.Name == name && asset.URL == releaseRepo+"/releases/download/"+release.Tag+"/"+name &&
			asset.Size > 0 && asset.Size <= maxUpdateSize && strings.HasPrefix(asset.Digest, "sha256:") {
			asset.Tag = release.Tag
			return asset, nil
		}
	}
	return updateAsset{}, errors.New("release package unavailable")
}

type updateWriter struct{}

func (updateWriter) Write(p []byte) (int, error) {
	if updateWrite(unsafe.SliceData(p), uint32(len(p))) == 0 {
		return 0, errors.New("write update to SD card")
	}
	return len(p), nil
}

func downloadUpdate(ctx context.Context, client *http.Client, asset updateAsset) error {
	digest, err := hex.DecodeString(strings.TrimPrefix(asset.Digest, "sha256:"))
	if err != nil || len(digest) != sha256.Size {
		return errors.New("invalid release checksum")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || (res.ContentLength >= 0 && res.ContentLength != asset.Size) {
		return errors.New("unexpected update download response")
	}
	if updateOpen() == 0 {
		return errors.New("open update file on SD card")
	}
	verified := false
	defer func() {
		if !verified {
			updateClose(0)
		}
	}()
	hash := sha256.New()
	n, err := io.CopyBuffer(io.MultiWriter(updateWriter{}, hash), io.LimitReader(res.Body, asset.Size+1), make([]byte, 16<<10))
	if err != nil {
		return fmt.Errorf("download update: %w", err)
	}
	if n != asset.Size || !slices.Equal(hash.Sum(nil), digest) {
		return errors.New("update checksum or size mismatch")
	}
	if updateClose(1) == 0 {
		return errors.New("finish writing update file")
	}
	verified = true
	return nil
}
