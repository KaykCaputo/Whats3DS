package inbox

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// The pinned Whatsmeow SQL store uses bare user IDs in this mapping table.
// Use the current transaction rather than calling its LID store while holding
// the only SQL connection. Never infer identity from a display name.
func Canonical(ctx context.Context, q Execer, jid string) (string, error) {
	if !strings.HasSuffix(jid, "@lid") {
		return jid, nil
	}
	var pn string
	err := q.QueryRowContext(ctx, `SELECT pn FROM whatsmeow_lid_map WHERE lid=?`, strings.TrimSuffix(jid, "@lid")).Scan(&pn)
	if errors.Is(err, sql.ErrNoRows) {
		return jid, nil
	}
	if err != nil {
		return "", err
	}
	if pn == "" {
		return jid, nil
	}
	return pn + "@s.whatsapp.net", nil
}

const aliasPairs = `SELECT m.lid||'@lid' FROM whatsmeow_lid_map m WHERE m.pn<>'' AND (
EXISTS(SELECT 1 FROM ui_chats WHERE account=?1 AND jid=m.lid||'@lid') OR
EXISTS(SELECT 1 FROM ui_pin_overrides WHERE account=?1 AND jid=m.lid||'@lid') OR
EXISTS(SELECT 1 FROM ui_history_pins WHERE account=?1 AND jid=m.lid||'@lid') OR
EXISTS(SELECT 1 FROM ui_read_state WHERE account=?1 AND jid=m.lid||'@lid') OR
EXISTS(SELECT 1 FROM ui_receipts WHERE account=?1 AND jid=m.lid||'@lid') OR
EXISTS(SELECT 1 FROM ui_media WHERE account=?1 AND jid=m.lid||'@lid') OR
EXISTS(SELECT 1 FROM ui_messages WHERE account=?1 AND jid=m.lid||'@lid') OR
EXISTS(SELECT 1 FROM ui_deletions WHERE account=?1 AND jid=m.lid||'@lid')) LIMIT 1`
const mergeOverrides = `INSERT INTO ui_pin_overrides(account,jid,pinned,stamp)
SELECT account,?,pinned,stamp FROM ui_pin_overrides WHERE account=? AND jid=?
ON CONFLICT(account,jid) DO UPDATE SET pinned=excluded.pinned,stamp=excluded.stamp
WHERE excluded.stamp>ui_pin_overrides.stamp OR (excluded.stamp=ui_pin_overrides.stamp AND excluded.pinned<ui_pin_overrides.pinned)`
const mergeDeletions = `INSERT INTO ui_deletions(account,jid,id,stamp)
SELECT account,?,id,stamp FROM ui_deletions WHERE account=? AND jid=?
ON CONFLICT(account,jid,id) DO UPDATE SET stamp=max(ui_deletions.stamp,excluded.stamp)`
const mergeChat = `INSERT INTO ui_chats(account,jid,name,rank,updated,unread,avatar,avatar_checked)
 SELECT account,?,name,rank,updated,unread,avatar,avatar_checked FROM ui_chats WHERE account=? AND jid=?
 ON CONFLICT(account,jid) DO UPDATE SET
 name=CASE WHEN excluded.name<>'' AND (ui_chats.name='' OR excluded.rank>ui_chats.rank) THEN excluded.name ELSE ui_chats.name END,
 rank=max(ui_chats.rank,excluded.rank),updated=max(ui_chats.updated,excluded.updated),
 unread=max(ui_chats.unread,excluded.unread),
 avatar=CASE WHEN ui_chats.avatar IS NULL OR (excluded.avatar IS NOT NULL AND excluded.avatar_checked>ui_chats.avatar_checked) THEN excluded.avatar ELSE ui_chats.avatar END,
 avatar_checked=max(ui_chats.avatar_checked,excluded.avatar_checked)`
const mergeMessages = `INSERT OR IGNORE INTO ui_messages(account,jid,id,sender,sender_jid,body,stamp,outgoing,quote_id,quote_jid,quote_text) SELECT account,?,id,sender,sender_jid,body,stamp,outgoing,quote_id,quote_jid,quote_text FROM ui_messages WHERE account=? AND jid=?`
const mergePins = `INSERT INTO ui_history_pins(account,jid,pin) SELECT account,?,pin FROM ui_history_pins WHERE account=? AND jid=? ON CONFLICT(account,jid) DO UPDATE SET pin=CASE WHEN ui_history_pins.pin=0 THEN 0 ELSE max(ui_history_pins.pin,excluded.pin) END`
const deleteAliasPins = `DELETE FROM ui_history_pins WHERE account=? AND jid=?`
const mergeMedia = `INSERT INTO ui_media(account,jid,id,kind,descriptor,embedded,preview,checked)
SELECT account,?,id,kind,descriptor,embedded,preview,checked FROM ui_media WHERE account=? AND jid=?
ON CONFLICT(account,jid,id) DO UPDATE SET
descriptor=COALESCE(ui_media.descriptor,excluded.descriptor),embedded=COALESCE(ui_media.embedded,excluded.embedded),
preview=COALESCE(ui_media.preview,excluded.preview),checked=min(ui_media.checked,excluded.checked)`
const mergeReceipts = `INSERT INTO ui_receipts(account,jid,id,state) SELECT account,?,id,state FROM ui_receipts WHERE account=? AND jid=?
ON CONFLICT(account,jid,id) DO UPDATE SET state=max(ui_receipts.state,excluded.state)`
const mergeReadState = `INSERT INTO ui_read_state(account,jid,read_through,history_at)
SELECT account,?,read_through,history_at FROM ui_read_state WHERE account=? AND jid=?
ON CONFLICT(account,jid) DO UPDATE SET read_through=max(ui_read_state.read_through,excluded.read_through),
history_at=max(ui_read_state.history_at,excluded.history_at)`
const deleteAliasReadState = `DELETE FROM ui_read_state WHERE account=? AND jid=?`
const deleteAliasReceipts = `DELETE FROM ui_receipts WHERE account=? AND jid=?`
const deleteAliasMedia = `DELETE FROM ui_media WHERE account=? AND jid=?`
const deleteAliasMessages = `DELETE FROM ui_messages WHERE account=? AND jid=?`
const deleteAliasChat = `DELETE FROM ui_chats WHERE account=? AND jid=?`

func (s Store) Reconcile(ctx context.Context) error {
	_, err := s.ReconcileOne(ctx)
	return err
}

func (s Store) ReconcileOne(ctx context.Context) (bool, error) {
	var alias string
	err := s.DB.QueryRowContext(ctx, aliasPairs, s.Account).Scan(&alias)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	target, err := Canonical(ctx, tx, alias)
	if err != nil || target == alias {
		return false, err
	}
	for _, query := range []string{mergeChat, mergeMessages, mergePins, mergeOverrides, mergeMedia, mergeReceipts, mergeReadState, mergeDeletions} {
		if _, err := tx.ExecContext(ctx, query, target, s.Account, alias); err != nil {
			return false, err
		}
	}
	for _, query := range []string{deleteAliasMessages, deleteAliasChat, deleteAliasPins, deleteAliasMedia, deleteAliasReceipts, deleteAliasReadState,
		`DELETE FROM ui_pin_overrides WHERE account=? AND jid=?`, `DELETE FROM ui_deletions WHERE account=? AND jid=?`} {
		if _, err := tx.ExecContext(ctx, query, s.Account, alias); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// Explicit refresh retries negative avatar entries without removing cached photos.
func (s Store) RetryMissingAvatars(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE ui_chats SET avatar_checked=0 WHERE account=? AND (avatar IS NULL OR length(avatar)=0) AND avatar_checked<>0`, s.Account)
	return err
}
