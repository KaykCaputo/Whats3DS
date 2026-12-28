package inbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestStickerCatalogUpgradeForcesDescriptorRefresh(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER);
CREATE TABLE ui_favorite_stickers(account TEXT NOT NULL,hash BLOB NOT NULL,descriptor BLOB,PRIMARY KEY(account,hash));
CREATE TABLE ui_sticker_catalog_sync(account TEXT PRIMARY KEY,version INTEGER NOT NULL);
INSERT INTO ui_sticker_catalog_sync VALUES('123@s.whatsapp.net',3);`); err != nil {
		t.Fatal(err)
	}
	s := Store{DB: db, Account: "123@s.whatsapp.net"}
	if err := s.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	var hasPosition bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('ui_favorite_stickers') WHERE name='position')`).Scan(&hasPosition); err != nil || !hasPosition {
		t.Fatalf("favorite position migration = %t, err = %v", hasPosition, err)
	}
	synced, err := s.StickersSynced(context.Background())
	if err != nil || synced {
		t.Fatalf("version 3 catalog should require refresh: synced=%t err=%v", synced, err)
	}
	if err := s.MarkStickersSynced(context.Background()); err != nil {
		t.Fatal(err)
	}
	synced, err = s.StickersSynced(context.Background())
	if err != nil || !synced {
		t.Fatalf("version 4 catalog should be current: synced=%t err=%v", synced, err)
	}
}

func TestStickerFilePersistsAndRejectsCorruptedChunks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inbox.sqlite")
	open := func() *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	ctx := t.Context()
	s := Store{DB: open(), Account: "123@s.whatsapp.net"}
	if _, err := s.DB.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(animatedStickerSampleA)
	// Seed two entries at the byte ceiling without writing 64 MiB of fixture data.
	if _, err := s.DB.Exec(`INSERT INTO ui_sticker_files VALUES (?,x'01',?,1),(?,x'02',?,2);
INSERT INTO ui_sticker_file_chunks VALUES (?,x'01',0,x'01')`,
		s.Account, stickerCacheBytes/2, s.Account, stickerCacheBytes/2, s.Account); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveStickerFile(ctx, hash[:], animatedStickerSampleA); err != nil {
		t.Fatal(err)
	}
	var evicted, retained int
	if err := s.DB.QueryRow(`SELECT (SELECT count(*) FROM ui_sticker_file_chunks WHERE hash=x'01'),
		(SELECT count(*) FROM ui_sticker_files WHERE hash=x'02')`).Scan(&evicted, &retained); err != nil || evicted != 0 || retained != 1 {
		t.Fatalf("cache eviction left %d old chunks and %d newer entries: %v", evicted, retained, err)
	}
	s.DB.Close()
	s.DB = open()
	if got, err := s.StickerFile(ctx, hash[:], 64<<10); err != nil || got != nil {
		t.Fatalf("cache bypassed compact download limit: %d bytes, %v", len(got), err)
	}
	if got, err := s.StickerFile(ctx, hash[:], stickerFileMax); err != nil || !bytes.Equal(got, animatedStickerSampleA) {
		t.Fatalf("cached sticker after reopening: %d bytes, %v", len(got), err)
	}
	if _, err := s.DB.Exec(`DELETE FROM ui_sticker_file_chunks WHERE part=1`); err != nil {
		t.Fatal(err)
	}
	if got, err := s.StickerFile(ctx, hash[:], stickerFileMax); err != nil || got != nil {
		t.Fatalf("corrupted cache hit: %d bytes, %v", len(got), err)
	}
}

func TestTrimPreviewsKeepsMessagesAndRecentThumbnails(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER,archived INTEGER)`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	s := Store{DB: db, Account: "me"}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ui_media(account,jid,id,kind,preview,checked)
VALUES ('me','chat','video',?1,x'02',9), ('other','chat','photo',1,x'02',9)`, VideoKind); err != nil {
		t.Fatal(err)
	}
	const total = keptPreviews + trimBatch + 5
	if _, err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?1)
INSERT INTO ui_media(account,jid,id,kind,embedded,preview,checked) SELECT 'me','chat',i,1,x'01',x'02',9 FROM n`, total); err != nil {
		t.Fatal(err)
	}
	for pass, want := range []bool{true, false, false} {
		if more, err := s.TrimPreviews(ctx); err != nil || more != want {
			t.Fatalf("pass %d: more=%v err=%v", pass, more, err)
		}
	}
	var rows, embedded, previews, oldest int
	if err := db.QueryRow(`SELECT count(*),count(embedded),count(preview),min(CASE WHEN preview IS NOT NULL THEN CAST(id AS INTEGER) END) FROM ui_media WHERE account='me' AND kind=1`).Scan(&rows, &embedded, &previews, &oldest); err != nil {
		t.Fatal(err)
	}
	if rows != total || embedded != total || previews != keptPreviews || oldest != total-keptPreviews+1 {
		t.Fatalf("rows=%d embedded=%d previews=%d oldest=%d", rows, embedded, previews, oldest)
	}
	var protected int
	if err := db.QueryRow(`SELECT count(*) FROM ui_media WHERE id IN ('video','photo') AND preview=x'02' AND checked=9`).Scan(&protected); err != nil || protected != 2 {
		t.Fatalf("protected previews=%d err=%v", protected, err)
	}
}

func TestCachedPreviewBounds(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(MediaSchema); err != nil {
		t.Fatal(err)
	}
	s := Store{DB: db, Account: "account"}
	key := MediaKey{JID: "chat", ID: "video"}
	for _, n := range []int{PreviewBytes, AvatarStride - 1, PreviewBytes + 1, 1 << 20} {
		if _, err = db.Exec("INSERT OR REPLACE INTO ui_media(account,jid,id,kind,preview) VALUES(?,?,?,?,zeroblob(?))", s.Account, key.JID, key.ID, VideoKind, n); err != nil {
			t.Fatal(err)
		}
		got, err := s.CachedPreview(t.Context(), key)
		if n > PreviewBytes {
			if err != sql.ErrNoRows || got != nil {
				t.Errorf("oversized preview returned %d bytes, err=%v", len(got), err)
			}
		} else if err != nil || len(got) != n {
			t.Errorf("preview size %d returned %d bytes, err=%v", n, len(got), err)
		}
	}
}
