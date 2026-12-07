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
	if _, err := db.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER);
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
	if _, err := s.DB.Exec(`CREATE TABLE whatsmeow_chat_settings(our_jid TEXT,chat_jid TEXT,pinned INTEGER)`); err != nil {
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
