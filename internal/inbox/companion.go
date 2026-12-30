package inbox

import (
	"context"
	"database/sql"
	"runtime"
	"time"
)

// Only call this after authenticating both companion IDs as the same owner.
func (s Store) RecoverCompanion(ctx context.Context, source string) error {
	var complete bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ui_companion_recovery WHERE account=? AND source=?)`, s.Account, source).Scan(&complete)
	if err != nil || complete || source == s.Account {
		return err
	}
	// Preserve consumed markers without copying any view-once media.
	_, err = s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO ui_opened_photos(account,id)
SELECT ?,id FROM ui_opened_photos WHERE account=?`, s.Account, source)
	if err != nil {
		return err
	}
	after := ""
	for {
		var through sql.NullString
		err := s.DB.QueryRowContext(ctx, `SELECT max(jid) FROM (
SELECT jid FROM ui_chats WHERE account=? AND jid>? ORDER BY jid LIMIT 24)`,
			source, after).Scan(&through)
		if err != nil {
			return err
		}
		if !through.Valid {
			_, err = s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO ui_companion_recovery(account,source) VALUES (?,?)`, s.Account, source)
			return err
		}
		if err := s.copyCompanionBatch(ctx, source, after, through.String); err != nil {
			return err
		}
		after = through.String
		runtime.Gosched()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
}

const copyCompanionChats = `INSERT INTO ui_chats(account,jid,name,rank,updated,unread,avatar,avatar_checked)
SELECT ?,jid,name,rank,CASE WHEN updated>=?5 THEN updated ELSE 0 END,0,avatar,avatar_checked FROM ui_chats WHERE account=?2 AND jid>?3 AND jid<=?4
ON CONFLICT(account,jid) DO UPDATE SET
name=CASE WHEN excluded.name<>'' AND (ui_chats.name='' OR excluded.rank>ui_chats.rank) THEN excluded.name ELSE ui_chats.name END,
rank=max(ui_chats.rank,excluded.rank), updated=max(ui_chats.updated,excluded.updated),
avatar=COALESCE(ui_chats.avatar,excluded.avatar),
avatar_checked=CASE WHEN ui_chats.avatar IS NULL THEN excluded.avatar_checked ELSE ui_chats.avatar_checked END`

const copyCompanionMessages = `INSERT OR IGNORE INTO ui_messages(account,jid,id,sender,sender_jid,body,stamp,outgoing,quote_id,quote_jid,quote_text)
SELECT ?1,jid,id,sender,sender_jid,body,stamp,outgoing,quote_id,quote_jid,quote_text FROM ui_messages m
WHERE account=?2 AND jid>?3 AND jid<=?4 AND stamp>=?5
AND NOT EXISTS(SELECT 1 FROM ui_deletions d WHERE d.account=?1 AND d.jid=m.jid AND d.id IN ('',m.id) AND (d.id<>'' OR d.stamp>=m.stamp))`

const copyCompanionMedia = `INSERT INTO ui_media(account,jid,id,kind,descriptor,embedded,preview,checked)
SELECT ?,jid,id,kind,descriptor,embedded,preview,0 FROM ui_media p WHERE account=?2 AND jid>?3 AND jid<=?4
AND NOT EXISTS(SELECT 1 FROM ui_opened_photos o WHERE o.account=?1 AND o.id=p.id)
AND EXISTS(SELECT 1 FROM ui_messages m WHERE m.account=?1 AND m.jid=p.jid AND m.id=p.id AND m.stamp>=?5)
ON CONFLICT(account,jid,id) DO UPDATE SET
descriptor=COALESCE(ui_media.descriptor,excluded.descriptor),embedded=COALESCE(ui_media.embedded,excluded.embedded),
preview=COALESCE(ui_media.preview,excluded.preview),
checked=CASE WHEN ui_media.preview IS NULL THEN 0 ELSE ui_media.checked END`

const copyCompanionReceipts = `INSERT INTO ui_receipts(account,jid,id,state)
SELECT ?,jid,id,state FROM ui_receipts r WHERE account=?2 AND jid>?3 AND jid<=?4
AND EXISTS(SELECT 1 FROM ui_messages m WHERE m.account=?1 AND m.jid=r.jid AND m.id=r.id AND m.stamp>=?5)
ON CONFLICT(account,jid,id) DO UPDATE SET state=max(ui_receipts.state,excluded.state)`

const copyCompanionReads = `INSERT OR IGNORE INTO ui_read_state(account,jid,read_through,history_at)
SELECT ?1,r.jid,r.read_through,0 FROM ui_read_state r JOIN ui_chats c ON c.account=?1 AND c.jid=r.jid
WHERE r.account=?2 AND r.jid>?3 AND r.jid<=?4 AND r.read_through>=?5 AND c.unread=0`

func (s Store) copyCompanionBatch(ctx context.Context, source, after, through string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, query := range []string{copyCompanionChats, copyCompanionMessages, copyCompanionMedia, copyCompanionReceipts, copyCompanionReads} {
		if _, err := tx.ExecContext(ctx, query, s.Account, source, after, through, HistoryCutoff(time.Now())); err != nil {
			return err
		}
	}
	return tx.Commit()
}
