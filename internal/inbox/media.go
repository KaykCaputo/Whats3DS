package inbox

import (
	"context"
	"database/sql"
	"errors"
)

const VideoKind = 4

const MediaSchema = `CREATE TABLE IF NOT EXISTS ui_media (account TEXT NOT NULL,jid TEXT NOT NULL,id TEXT NOT NULL,kind INTEGER NOT NULL,descriptor BLOB,embedded BLOB,preview BLOB,checked INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(account,jid,id));
CREATE INDEX IF NOT EXISTS ui_media_with_preview ON ui_media(account) WHERE preview IS NOT NULL;
CREATE INDEX IF NOT EXISTS ui_media_kind_by_chat ON ui_media(account,jid,kind);
CREATE TABLE IF NOT EXISTS ui_sticker_previews (account TEXT NOT NULL,hash BLOB NOT NULL,pixels BLOB NOT NULL,stamp INTEGER NOT NULL,PRIMARY KEY(account,hash));` + stickerCacheSchema

const (
	keptPreviews = 300
	trimBatch    = 32
)

func (s Store) TrimPreviews(ctx context.Context) (more bool, err error) {
	result, err := s.DB.ExecContext(ctx, `UPDATE ui_media SET preview=NULL,checked=0 WHERE rowid IN (
SELECT rowid FROM ui_media WHERE account=?1 AND preview IS NOT NULL AND (kind<>?4 OR length(embedded)>0) ORDER BY rowid DESC LIMIT ?2 OFFSET ?3)`,
		s.Account, trimBatch, keptPreviews, VideoKind)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == trimBatch, err
}

type MediaKey struct{ JID, ID string }
type Media struct {
	Kind                          int
	Descriptor, Embedded, Preview []byte
	Checked                       int64
}

// Older rows store the last check time. A negative value stores an explicit
// retry deadline after a temporary download failure.
func (m Media) PreviewDue(now int64) bool {
	if m.Checked < 0 {
		return now >= -m.Checked
	}
	return m.Checked == 0 || now-m.Checked >= 3600
}

func (s Store) SaveMedia(ctx context.Context, q Execer, key MediaKey, m Media) error {
	return s.saveMedia(ctx, q, key, m, false)
}

// ImportMedia fills missing media without replacing a descriptor already saved.
func (s Store) ImportMedia(ctx context.Context, q Execer, key MediaKey, m Media) error {
	return s.saveMedia(ctx, q, key, m, true)
}

func (s Store) saveMedia(ctx context.Context, q Execer, key MediaKey, m Media, historical bool) error {
	if key.ID == "" || (len(m.Descriptor) == 0 && len(m.Embedded) == 0) {
		return nil
	}
	var err error
	key.JID, err = Canonical(ctx, q, key.JID)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO ui_media(account,jid,id,kind,descriptor,embedded) VALUES(?,?,?,?,?,?) ON CONFLICT(account,jid,id) DO UPDATE SET
descriptor=CASE WHEN ?7 THEN COALESCE(ui_media.descriptor,excluded.descriptor) ELSE COALESCE(excluded.descriptor,ui_media.descriptor) END,
embedded=COALESCE(excluded.embedded,ui_media.embedded),checked=CASE WHEN ui_media.preview IS NULL THEN 0 ELSE ui_media.checked END`, s.Account, key.JID, key.ID, m.Kind, m.Descriptor, m.Embedded, historical)
	return err
}
func (s Store) Media(ctx context.Context, key MediaKey) (Media, error) {
	var m Media
	err := s.DB.QueryRowContext(ctx, `SELECT kind,descriptor,embedded,preview,checked FROM ui_media WHERE account=? AND jid=? AND id=?`, s.Account, key.JID, key.ID).Scan(&m.Kind, &m.Descriptor, &m.Embedded, &m.Preview, &m.Checked)
	if errors.Is(err, sql.ErrNoRows) {
		return Media{}, nil
	}
	return m, err
}
func (s Store) FinishMedia(ctx context.Context, key MediaKey, preview []byte, checked int64) error {
	j, err := Canonical(ctx, s.DB, key.JID)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `UPDATE ui_media SET preview=?,checked=? WHERE account=? AND jid=? AND id=?`, preview, checked, s.Account, j, key.ID)
	return err
}
func (s Store) RetryMedia(ctx context.Context, jid string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE ui_media SET checked=0 WHERE account=? AND jid=? AND preview IS NULL AND checked<>0`, s.Account, jid)
	return err
}

const CachedPreviewQuery = `SELECT preview FROM ui_media WHERE account=? AND jid=? AND id=?
AND length(preview) IN (?,?)`

func (s Store) CachedPreview(ctx context.Context, key MediaKey) ([]byte, error) {
	var preview []byte
	err := s.DB.QueryRowContext(ctx, CachedPreviewQuery, s.Account, key.JID, key.ID, PreviewBytes, AvatarStride-1).Scan(&preview)
	return preview, err
}

// EmbeddedPreview reads only the small thumbnail needed for offline decoding.
func (s Store) EmbeddedPreview(ctx context.Context, key MediaKey, limit int) ([]byte, error) {
	var data []byte
	err := s.DB.QueryRowContext(ctx, `SELECT embedded FROM ui_media WHERE account=? AND jid=? AND id=?
AND preview IS NULL AND length(embedded) BETWEEN 1 AND ?`, s.Account, key.JID, key.ID, limit).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return data, err
}

func (s Store) StickersSynced(ctx context.Context) (bool, error) {
	var synced bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ui_sticker_catalog_sync WHERE account=? AND version>=4)`, s.Account).Scan(&synced)
	return synced, err
}

func (s Store) MarkStickersSynced(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO ui_sticker_catalog_sync(account,version) VALUES(?,4)
ON CONFLICT(account) DO UPDATE SET version=excluded.version`, s.Account)
	return err
}

// StickerThumbnail reuses a verified thumbnail across chats and the gallery.
func (s Store) StickerThumbnail(ctx context.Context, hash []byte) ([]byte, error) {
	var pixels []byte
	err := s.DB.QueryRowContext(ctx, `SELECT pixels FROM ui_sticker_previews WHERE account=? AND hash=?`, s.Account, hash).Scan(&pixels)
	return pixels, err
}

func (s Store) SaveStickerThumbnail(ctx context.Context, hash, pixels []byte, stamp int64) error {
	if len(hash) != 32 || len(pixels) != PreviewBytes {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO ui_sticker_previews(account,hash,pixels,stamp) VALUES(?,?,?,?)
ON CONFLICT(account,hash) DO UPDATE SET stamp=excluded.stamp`, s.Account, hash, pixels, stamp)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM ui_sticker_previews WHERE account=?1 AND hash IN
(SELECT hash FROM ui_sticker_previews WHERE account=?1 ORDER BY stamp DESC,rowid DESC LIMIT -1 OFFSET 256)`, s.Account)
	if err != nil {
		return err
	}
	return tx.Commit()
}
