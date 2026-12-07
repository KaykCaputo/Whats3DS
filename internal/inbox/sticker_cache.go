package inbox

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"
)

const stickerCacheSchema = `
CREATE TABLE IF NOT EXISTS ui_sticker_files (account TEXT NOT NULL,hash BLOB NOT NULL,size INTEGER NOT NULL,used INTEGER NOT NULL,PRIMARY KEY(account,hash));
CREATE TABLE IF NOT EXISTS ui_sticker_file_chunks (account TEXT NOT NULL,hash BLOB NOT NULL,part INTEGER NOT NULL,data BLOB NOT NULL,PRIMARY KEY(account,hash,part));
CREATE TRIGGER IF NOT EXISTS ui_sticker_file_deleted AFTER DELETE ON ui_sticker_files BEGIN
 DELETE FROM ui_sticker_file_chunks WHERE account=old.account AND hash=old.hash;
END;`

const stickerFileMax = 512 << 10
const stickerChunkSize = 32 << 10
const stickerCacheBytes = 64 << 20
const stickerCacheEntries = 512

func verifiedStickerFile(hash, data []byte) bool {
	return len(hash) == sha256.Size && len(data) >= 12 && len(data) <= stickerFileMax &&
		string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" &&
		sha256.Sum256(data) == *(*[sha256.Size]byte)(hash)
}

// StickerFile reads a reusable original from the SD database. SQLite only
// handles one chunk at a time, including when a sticker is near the size limit.
func (s Store) StickerFile(ctx context.Context, hash []byte, limit int) ([]byte, error) {
	if s.DB == nil || len(hash) != sha256.Size {
		return nil, nil
	}
	var size int
	err := s.DB.QueryRowContext(ctx, `SELECT size FROM ui_sticker_files WHERE account=? AND hash=?`, s.Account, hash).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || size < 12 || size > min(limit, stickerFileMax) {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT data FROM ui_sticker_file_chunks WHERE account=? AND hash=? ORDER BY part`, s.Account, hash)
	if err != nil {
		return nil, err
	}
	data := make([]byte, 0, size)
	for rows.Next() {
		var chunk sql.RawBytes
		if err := rows.Scan(&chunk); err != nil {
			rows.Close()
			return nil, err
		}
		if len(chunk) != min(stickerChunkSize, size-len(data)) || len(chunk) == 0 {
			break
		}
		data = append(data, chunk...)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(data) != size || !verifiedStickerFile(hash, data) {
		_, _ = s.DB.ExecContext(ctx, `DELETE FROM ui_sticker_files WHERE account=? AND hash=?`, s.Account, hash)
		return nil, nil
	}
	_, _ = s.DB.ExecContext(ctx, `UPDATE ui_sticker_files SET used=? WHERE account=? AND hash=?`, time.Now().UnixMilli(), s.Account, hash)
	return data, nil
}

// SaveStickerFile keeps at most 64 MiB of verified originals per account.
func (s Store) SaveStickerFile(ctx context.Context, hash, data []byte) error {
	if s.DB == nil || !verifiedStickerFile(hash, data) {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	if _, err := tx.ExecContext(ctx, `INSERT INTO ui_sticker_files(account,hash,size,used) VALUES(?,?,?,?)
ON CONFLICT(account,hash) DO UPDATE SET size=excluded.size,used=excluded.used`, s.Account, hash, len(data), now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM ui_sticker_file_chunks WHERE account=? AND hash=?`, s.Account, hash); err != nil {
		return err
	}
	for start := 0; start < len(data); start += stickerChunkSize {
		chunk := data[start:min(start+stickerChunkSize, len(data))]
		if _, err := tx.ExecContext(ctx, `INSERT INTO ui_sticker_file_chunks(account,hash,part,data) VALUES(?,?,?,?)`,
			s.Account, hash, start/stickerChunkSize, chunk); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM ui_sticker_files WHERE account=?1 AND hash IN (
 SELECT hash FROM (SELECT hash,sum(size) OVER recent AS total,row_number() OVER recent AS rank
 FROM ui_sticker_files WHERE account=?1 WINDOW recent AS (ORDER BY used DESC,rowid DESC))
 WHERE total>?2 OR rank>?3)`, s.Account, stickerCacheBytes, stickerCacheEntries); err != nil {
		return err
	}
	return tx.Commit()
}
