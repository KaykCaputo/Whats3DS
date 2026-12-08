package inbox

import (
	"context"
	"database/sql"
	"errors"
)

// ExpireMessages removes one batch of old local messages and associated media.
// Each transaction touches one chat so it can commit between foreground writes.
func (s Store) ExpireMessages(ctx context.Context, before int64) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var account, jid string
	err = tx.QueryRowContext(ctx, `SELECT account,jid FROM ui_messages WHERE stamp<? ORDER BY stamp LIMIT 1`, before).Scan(&account, &jid)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	const batch = `SELECT id FROM ui_messages WHERE account=?1 AND jid=?2 AND stamp<?3 ORDER BY stamp,id LIMIT 24`
	for _, table := range []string{"ui_media", "ui_receipts", "ui_messages"} {
		if _, err = tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE account=?1 AND jid=?2 AND id IN (`+batch+`)`, account, jid, before); err != nil {
			return false, err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE ui_chats SET
updated=COALESCE((SELECT stamp FROM ui_messages WHERE account=?1 AND jid=?2 ORDER BY stamp DESC LIMIT 1),0),
unread=CASE WHEN unread=0 THEN 0 ELSE min(unread,(SELECT count(*) FROM ui_messages m
 WHERE m.account=?1 AND m.jid=?2 AND m.stamp>=?3 AND NOT m.outgoing
 AND m.stamp>COALESCE((SELECT read_through FROM ui_read_state WHERE account=?1 AND jid=?2),0)
)) END WHERE account=?1 AND jid=?2`, account, jid, before); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// DeletionsSynced reports whether deletion actions have been replayed for this account.
func (s Store) DeletionsSynced(ctx context.Context) (bool, error) {
	var synced bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ui_deletion_sync WHERE account=?)`, s.Account).Scan(&synced)
	return synced, err
}

// MarkDeletionsSynced records a successful deletion snapshot.
func (s Store) MarkDeletionsSynced(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO ui_deletion_sync(account) VALUES (?)`, s.Account)
	return err
}

// MessageDeleted checks both chat-wide and individual deletion markers.
func (s Store) MessageDeleted(ctx context.Context, q Execer, jid, id string, stamp int64) (bool, error) {
	var deleted bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM ui_deletions d WHERE d.account=?1 AND d.jid IN (
 SELECT ?2 UNION ALL
 SELECT lid||'@lid' FROM whatsmeow_lid_map WHERE pn=substr(?2,1,instr(?2,'@')-1) AND ?2 LIKE '%@s.whatsapp.net'
) AND d.id IN ('',?3) AND (d.id<>'' OR d.stamp>=?4))`, s.Account, jid, id, stamp).Scan(&deleted)
	return deleted, err
}

// ApplyDeletion removes local rows and records the action for later history batches.
// An empty ID clears the conversation through stamp.
func (s Store) ApplyDeletion(ctx context.Context, q Execer, jid, id string, stamp int64) error {
	jid, err := Canonical(ctx, q, jid)
	if err != nil {
		return err
	}
	if err := s.preservePinnedOrderBeforeDeletion(ctx, q, jid); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO ui_deletions(account,jid,id,stamp) VALUES(?,?,?,?)
ON CONFLICT(account,jid,id) DO UPDATE SET stamp=max(ui_deletions.stamp,excluded.stamp)`, s.Account, jid, id, stamp); err != nil {
		return err
	}
	const scope = `account=?1 AND jid IN (
 SELECT ?2 UNION ALL
 SELECT lid||'@lid' FROM whatsmeow_lid_map WHERE pn=substr(?2,1,instr(?2,'@')-1) AND ?2 LIKE '%@s.whatsapp.net'
)`
	const messages = `SELECT jid,id FROM ui_messages WHERE ` + scope + ` AND
 ((?3='' AND stamp<=?4) OR (?3<>'' AND id=?3))`
	for _, table := range []string{"ui_media", "ui_receipts", "ui_messages"} {
		if _, err := q.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+scope+` AND
 ((?3<>'' AND id=?3) OR (?3='' AND (jid,id) IN (`+messages+`)))`, s.Account, jid, id, stamp); err != nil {
			return err
		}
	}
	if _, err := q.ExecContext(ctx, `UPDATE ui_chats SET
 updated=COALESCE((SELECT max(stamp) FROM ui_messages m WHERE (m.account,m.jid)=(ui_chats.account,ui_chats.jid)),0),
 unread=CASE WHEN ?3='' THEN min(unread,(SELECT count(*) FROM ui_messages m WHERE (m.account,m.jid)=(ui_chats.account,ui_chats.jid) AND NOT m.outgoing)) ELSE unread END
 WHERE `+scope, s.Account, jid, id); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM ui_read_state WHERE `+scope+`
 AND NOT EXISTS (SELECT 1 FROM ui_messages m WHERE m.account=?1 AND m.jid=ui_read_state.jid)`, s.Account, jid); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM ui_chats WHERE `+scope+`
 AND NOT EXISTS (SELECT 1 FROM ui_messages m WHERE m.account=?1 AND m.jid=ui_chats.jid)
 AND NOT (
  EXISTS (SELECT 1 FROM ui_history_pins p WHERE p.account=?1 AND p.jid IN (SELECT ?2 UNION ALL
   SELECT lid||'@lid' FROM whatsmeow_lid_map WHERE pn=substr(?2,1,instr(?2,'@')-1) AND ?2 LIKE '%@s.whatsapp.net') AND p.pin>0)
  OR EXISTS (SELECT 1 FROM ui_pin_overrides p WHERE p.account=?1 AND p.jid IN (SELECT ?2 UNION ALL
   SELECT lid||'@lid' FROM whatsmeow_lid_map WHERE pn=substr(?2,1,instr(?2,'@')-1) AND ?2 LIKE '%@s.whatsapp.net') AND p.pinned)
  OR EXISTS (SELECT 1 FROM whatsmeow_chat_settings p WHERE p.our_jid=?1 AND p.chat_jid IN (SELECT ?2 UNION ALL
   SELECT lid||'@lid' FROM whatsmeow_lid_map WHERE pn=substr(?2,1,instr(?2,'@')-1) AND ?2 LIKE '%@s.whatsapp.net') AND p.pinned)
 )`, s.Account, jid); err != nil {
		return err
	}
	return nil
}

// Chats without an explicit pin timestamp fall back to their latest message
// time for ordering. Preserve that value before deleting the latest message.
func (s Store) preservePinnedOrderBeforeDeletion(ctx context.Context, q Execer, jid string) error {
	const query = `SELECT c.updated,
COALESCE(o.pinned,COALESCE(pa.pinned,0) OR COALESCE(pp.pinned,0) OR max(COALESCE(h.pin,0),COALESCE(ha.pin,0))>0),
max(COALESCE(o.stamp,0),COALESCE(h.pin,0),COALESCE(ha.pin,0))
FROM ui_chats c
LEFT JOIN whatsmeow_lid_map l ON l.pn=substr(c.jid,1,instr(c.jid,'@')-1) AND c.jid LIKE '%@s.whatsapp.net'
LEFT JOIN ui_pin_overrides o ON o.account=c.account AND o.jid=(
 SELECT pin.jid FROM ui_pin_overrides pin WHERE pin.account=c.account
 AND pin.jid IN (c.jid,l.lid||'@lid') ORDER BY pin.stamp DESC,pin.jid DESC LIMIT 1
)
LEFT JOIN whatsmeow_chat_settings pp ON pp.our_jid=c.account AND pp.chat_jid=c.jid
LEFT JOIN whatsmeow_chat_settings pa ON pa.our_jid=c.account AND pa.chat_jid=l.lid||'@lid'
LEFT JOIN ui_history_pins h ON h.account=c.account AND h.jid=c.jid
LEFT JOIN ui_history_pins ha ON ha.account=c.account AND ha.jid=l.lid||'@lid'
WHERE c.account=? AND c.jid=?`
	var updated, pinOrder int64
	var pinned bool
	err := q.QueryRowContext(ctx, query, s.Account, jid).Scan(&updated, &pinned, &pinOrder)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || !pinned || updated <= 0 || pinOrder > 1 {
		return err
	}
	return s.SaveHistoryPin(ctx, q, jid, uint32(min(updated, int64(^uint32(0)))))
}
