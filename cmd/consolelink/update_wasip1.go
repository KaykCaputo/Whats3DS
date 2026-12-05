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
	"unsafe"
)

// Build scripts set the version for both release formats.
var appVersion = "0.1.5"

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

type updateAsset struct {
	Name   string
	Size   int64
	Digest string
	URL    string `json:"browser_download_url"`
}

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
