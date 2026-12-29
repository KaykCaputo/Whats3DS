//go:build !wasip1 && cgo

package whatsapp

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"google.golang.org/protobuf/proto"

	"whats3ds/internal/inbox"
)

type photoTransport func(*http.Request) (*http.Response, error)

func (f photoTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func encryptTestMedia(t *testing.T, original, key []byte, kind whatsmeow.MediaType) []byte {
	t.Helper()
	expanded, err := hkdf.Key(sha256.New, key, nil, string(kind), 112)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(expanded[16:48])
	if err != nil {
		t.Fatal(err)
	}
	padding := aes.BlockSize - len(original)%aes.BlockSize
	body := append(bytes.Clone(original), bytes.Repeat([]byte{byte(padding)}, padding)...)
	iv := expanded[:16]
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(body, body)
	mac := hmac.New(sha256.New, expanded[48:80])
	mac.Write(iv)
	mac.Write(body)
	return append(body, mac.Sum(nil)[:10]...)
}

func TestOpenPhotoUsesSignedOriginal(t *testing.T) {
	pngPhoto, err := os.ReadFile("testdata/original-photo.png")
	if err != nil {
		t.Fatal(err)
	}
	source, _, err := image.Decode(bytes.NewReader(pngPhoto))
	if err != nil {
		t.Fatal(err)
	}
	var jpegPhoto bytes.Buffer
	if err := jpeg.Encode(&jpegPhoto, source, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		original []byte
		corrupt  bool
		urlOnly  bool
		noHash   bool
		plain    bool
	}{
		{name: "PNG original", original: pngPhoto},
		{name: "JPEG original", original: jpegPhoto.Bytes()},
		{name: "PNG original with no direct path", original: pngPhoto, urlOnly: true},
		{name: "encrypted original without CDN checksum", original: pngPhoto, urlOnly: true, noHash: true},
		{name: "clear original with a stored media key", original: pngPhoto, urlOnly: true, noHash: true, plain: true},
		{name: "corrupt ciphertext without CDN checksum", original: pngPhoto, urlOnly: true, noHash: true, corrupt: true},
		{name: "corrupt download keeps preview", original: pngPhoto, corrupt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db, err := sql.Open("sqlite3", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER)"); err != nil {
				t.Fatal(err)
			}
			s := inbox.Store{DB: db, Account: "123@s.whatsapp.net"}
			if err := s.Init(ctx); err != nil {
				t.Fatal(err)
			}
			key := inbox.MediaKey{JID: "456@s.whatsapp.net", ID: "photo"}
			if err := s.Save(ctx, db, inbox.Message{JID: key.JID, ID: key.ID, Body: "[Image]", Stamp: 1}, false); err != nil {
				t.Fatal(err)
			}
			if stored, _, _, err := s.ImageDescriptor(ctx, key); err != nil || len(stored) != 0 {
				t.Fatalf("photo without saved media should remain recoverable, descriptor=%d bytes, err=%v", len(stored), err)
			}
			const signedURL = "https://media.example.whatsapp.net/image.enc?token=a%2Bb&signature=123"
			mediaKey := bytes.Repeat([]byte{74}, 32)
			encrypted := encryptTestMedia(t, tc.original, mediaKey, whatsmeow.MediaImage)
			hash, encryptedHash := sha256.Sum256(tc.original), sha256.Sum256(encrypted)
			photo := &waE2E.ImageMessage{
				URL: new(signedURL), DirectPath: new("/alternative.enc"),
				MediaKey: mediaKey, FileSHA256: hash[:], FileEncSHA256: encryptedHash[:],
				// The HTTP body is authoritative when the stored length is stale.
				FileLength: new(uint64(fullPhotoMax + 1)),
			}
			if tc.urlOnly {
				photo.DirectPath = nil
			}
			if tc.noHash {
				photo.FileEncSHA256 = nil
			}
			if tc.plain {
				encrypted = tc.original
			}
			descriptor, err := proto.Marshal(photo)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SaveMedia(ctx, db, key, inbox.Media{Kind: 1, Descriptor: descriptor}); err != nil {
				t.Fatal(err)
			}
			if err := s.ImportMedia(ctx, db, key, inbox.Media{Kind: 1, Descriptor: []byte{0xff}}); err != nil {
				t.Fatal(err)
			}
			preview, err := inbox.Preview(pngPhoto)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.FinishMedia(ctx, key, preview, 1); err != nil {
				t.Fatal(err)
			}
			if tc.corrupt {
				encrypted[0] ^= 1
			}
			requests := 0
			client := NewClient(&store.Device{}, &http.Client{Transport: MediaBudgetTransport{Base: photoTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				if r.URL.String() != signedURL {
					t.Fatalf("requested %q, want the original signed URL", r.URL)
				}
				return &http.Response{StatusCode: http.StatusOK, ContentLength: int64(len(encrypted)), Body: io.NopCloser(bytes.NewReader(encrypted))}, nil
			})}})
			got, err := OpenPhoto(ctx, client, s, key, true, inbox.DecodeViewer)
			if (err != nil) != tc.corrupt || requests != 1 || got.Preview != tc.corrupt {
				t.Fatalf("OpenPhoto returned preview=%t, requests=%d, err=%v", got.Preview, requests, err)
			}
			if tc.corrupt {
				return
			}
			if !tc.noHash && !tc.plain {
				file, err := os.CreateTemp(t.TempDir(), "photo")
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				if err := DownloadPhotoToFile(ctx, client, s, key, file); err != nil {
					t.Fatalf("stream original: %v", err)
				}
				raw := make([]byte, len(tc.original))
				if _, err := file.ReadAt(raw, 0); err != nil || !bytes.Equal(raw, tc.original) {
					t.Fatalf("streamed photo differs from the original: %v", err)
				}
			}

			want, err := inbox.DecodeViewer(ctx, tc.original, 640*640)
			if err != nil || got.Height != inbox.ViewerHeight || got.Width != want.Width || !bytes.Equal(got.Pixels, want.Pixels) {
				t.Fatalf("original %dx%d did not reach the viewer: %v", got.Width, got.Height, err)
			}
		})
	}
}

func TestDownloadPhotoVerifiesFileBeforeDisplay(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		name := "valid"
		if corrupt {
			name = "invalid encrypted data"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			db, err := sql.Open("sqlite3", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER)"); err != nil {
				t.Fatal(err)
			}
			s := inbox.Store{DB: db, Account: "123@s.whatsapp.net"}
			if err := s.Init(ctx); err != nil {
				t.Fatal(err)
			}
			const url = "https://media.example.whatsapp.net/photo.enc?token=a%2Bb"
			key := inbox.MediaKey{JID: "456@s.whatsapp.net", ID: "photo"}
			original := bytes.Repeat([]byte("photo sample"), 12000)
			mediaKey := bytes.Repeat([]byte{42}, 32)
			encrypted := encryptTestMedia(t, original, mediaKey, whatsmeow.MediaImage)
			hash, encryptedHash := sha256.Sum256(original), sha256.Sum256(encrypted)
			descriptor, err := proto.Marshal(&waE2E.ImageMessage{
				URL: new(url), FileLength: new(uint64(len(original))), MediaKey: mediaKey,
				FileSHA256: hash[:], FileEncSHA256: encryptedHash[:],
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Save(ctx, db, inbox.Message{JID: key.JID, ID: key.ID, Stamp: time.Now().Unix(), Body: "[Image]"}, false); err != nil {
				t.Fatal(err)
			}
			if err := s.SaveMedia(ctx, db, key, inbox.Media{Kind: 1, Descriptor: descriptor}); err != nil {
				t.Fatal(err)
			}
			if corrupt {
				encrypted[0] ^= 1
			}
			client := NewClient(&store.Device{}, &http.Client{Transport: MediaBudgetTransport{Base: photoTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != url {
					t.Fatalf("download requested %q, want %q", r.URL, url)
				}
				return &http.Response{StatusCode: http.StatusOK, ContentLength: int64(len(encrypted)), Body: io.NopCloser(bytes.NewReader(encrypted))}, nil
			})}})
			file, err := os.CreateTemp(t.TempDir(), "photo")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			err = DownloadPhotoToFile(ctx, client, s, key, file)
			if corrupt {
				if err == nil {
					t.Fatal("altered photo was accepted for display")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len(original))
			if _, err := file.ReadAt(got, 0); err != nil || !bytes.Equal(got, original) {
				t.Fatalf("authenticated photo written incorrectly: %v", err)
			}
		})
	}
}

func TestStickerUsesSignedDirectPathAfterExpiredURL(t *testing.T) {
	original := []byte("sticker payload")
	key := bytes.Repeat([]byte{19}, 32)
	encrypted := encryptTestMedia(t, original, key, whatsmeow.MediaImage)
	hash := sha256.Sum256(original)
	const expired = "https://media.example.whatsapp.net/sticker.enc?token=expired"
	const path = "/sticker.enc?token=a%2Bb&oe=2"
	requests := 0
	client := NewClient(&store.Device{}, &http.Client{Transport: MediaBudgetTransport{Base: photoTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		switch r.URL.String() {
		case expired:
			return &http.Response{StatusCode: http.StatusGone, Body: http.NoBody}, nil
		case "https://mmg.whatsapp.net" + path:
			return &http.Response{StatusCode: http.StatusOK, ContentLength: int64(len(encrypted)),
				Body: io.NopCloser(bytes.NewReader(encrypted))}, nil
		default:
			t.Fatalf("unexpected sticker URL %q", r.URL.String())
			return nil, nil
		}
	})}})
	got, err := DownloadSticker(t.Context(), client, inbox.Store{}, inbox.MediaKey{}, &waE2E.StickerMessage{
		URL: new(expired), DirectPath: new(path), MediaKey: key, FileSHA256: hash[:],
	})
	if err != nil || requests != 2 || !bytes.Equal(got, original) {
		t.Fatalf("downloaded %q with %d requests, err %v", got, requests, err)
	}
}

func TestVideoDownload(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER)"); err != nil {
		t.Fatal(err)
	}
	s := inbox.Store{DB: db, Account: "123@s.whatsapp.net"}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	key := inbox.MediaKey{JID: "456@s.whatsapp.net", ID: "video"}
	if err := s.Save(ctx, db, inbox.Message{JID: key.JID, ID: key.ID, Stamp: time.Now().Unix(), Body: "[Video]"}, false); err != nil {
		t.Fatal(err)
	}
	original := append([]byte("\x00\x00\x00\x18ftypisom"), make([]byte, 100000)...)
	mediaKey := bytes.Repeat([]byte{42}, 32)
	encrypted := encryptTestMedia(t, original, mediaKey, whatsmeow.MediaVideo)
	hash, encHash := sha256.Sum256(original), sha256.Sum256(encrypted)
	for _, name := range []string{"valid", "corrupt", "too large", "view once", "wrong length"} {
		t.Run(name, func(t *testing.T) {
			v := &waE2E.VideoMessage{URL: new("https://media.example.whatsapp.net/video.enc"), FileLength: new(uint64(len(original))), MediaKey: mediaKey, FileSHA256: hash[:], FileEncSHA256: encHash[:]}
			body := bytes.Clone(encrypted)
			switch name {
			case "too large":
				v.FileLength = new(uint64(VideoMax + 1))
			case "view once":
				v.ViewOnce = new(true)
			case "corrupt":
				body[0] ^= 1
			case "wrong length":
				v.FileLength = new(uint64(1))
			}
			raw, err := proto.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.SaveMedia(ctx, db, key, inbox.Media{Kind: inbox.VideoKind, Descriptor: raw}); err != nil {
				t.Fatal(err)
			}
			c := NewClient(&store.Device{}, &http.Client{Transport: MediaBudgetTransport{Base: photoTransport(func(r *http.Request) (*http.Response, error) {
				if name == "view once" || name == "too large" {
					t.Fatal("unexpected download")
				}
				return &http.Response{StatusCode: 200, ContentLength: -1, Body: io.NopCloser(bytes.NewReader(body))}, nil
			})}})
			f, err := os.CreateTemp(t.TempDir(), "video")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			err = DownloadVideoToFile(ctx, c, s, key, f)
			if name != "valid" {
				if err == nil {
					t.Fatal("invalid video accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(f.Name())
			if err != nil || !bytes.Equal(got, original) {
				t.Fatal("incorrect video content")
			}
		})
	}
}

func TestVideoPlaybackLimits(t *testing.T) {
	for _, tc := range []struct {
		width, height uint32
		old, newer    bool
	}{
		{432, 256, false, false}, {256, 432, false, false}, {0, 1080, false, false}, {640, 360, true, false}, {496, 864, true, false}, {865, 400, true, true}, {500, 500, true, true},
	} {
		raw, err := proto.Marshal(&waE2E.VideoMessage{Width: &tc.width, Height: &tc.height})
		if err != nil || VideoExceedsScreen(raw, false) != tc.old || VideoExceedsScreen(raw, true) != tc.newer {
			t.Fatalf("unexpected playback eligibility at %dx%d", tc.width, tc.height)
		}
	}
}
