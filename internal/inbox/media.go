package inbox

import (
	"context"
	"database/sql"
	"errors"
)

const MediaSchema = `CREATE TABLE IF NOT EXISTS ui_media (account TEXT NOT NULL,jid TEXT NOT NULL,id TEXT NOT NULL,kind INTEGER NOT NULL,descriptor BLOB,embedded BLOB,preview BLOB,checked INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(account,jid,id));`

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
	if key.ID == "" || (len(m.Descriptor) == 0 && len(m.Embedded) == 0) {
		return nil
	}
	var err error
	key.JID, err = Canonical(ctx, q, key.JID)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO ui_media(account,jid,id,kind,descriptor,embedded) VALUES(?,?,?,?,?,?) ON CONFLICT(account,jid,id) DO UPDATE SET descriptor=COALESCE(excluded.descriptor,ui_media.descriptor),embedded=COALESCE(excluded.embedded,ui_media.embedded),checked=CASE WHEN ui_media.preview IS NULL THEN 0 ELSE ui_media.checked END`, s.Account, key.JID, key.ID, m.Kind, m.Descriptor, m.Embedded)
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

func (s Store) CachedPreview(ctx context.Context, key MediaKey) ([]byte, error) {
	var preview []byte
	err := s.DB.QueryRowContext(ctx, `SELECT preview FROM ui_media WHERE account=? AND jid=? AND id=?`,
		s.Account, key.JID, key.ID).Scan(&preview)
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
