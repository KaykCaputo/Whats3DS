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

const aliasPairs = `SELECT c.jid, m.pn||'@s.whatsapp.net' FROM ui_chats c JOIN whatsmeow_lid_map m ON m.lid=substr(c.jid,1,instr(c.jid,'@')-1) WHERE c.account=? AND c.jid LIKE '%@lid' AND m.pn<>'' LIMIT 1`
const mergeChat = `INSERT INTO ui_chats(account,jid,name,rank,updated,unread,avatar,avatar_checked)
 SELECT account,?,name,rank,updated,unread,avatar,avatar_checked FROM ui_chats WHERE account=? AND jid=?
 ON CONFLICT(account,jid) DO UPDATE SET
 name=CASE WHEN excluded.name<>'' AND (ui_chats.name='' OR excluded.rank>ui_chats.rank) THEN excluded.name ELSE ui_chats.name END,
 rank=max(ui_chats.rank,excluded.rank),updated=max(ui_chats.updated,excluded.updated),
 unread=max(ui_chats.unread,excluded.unread),
 avatar=CASE WHEN excluded.avatar_checked>ui_chats.avatar_checked THEN excluded.avatar ELSE ui_chats.avatar END,
 avatar_checked=max(ui_chats.avatar_checked,excluded.avatar_checked)`
const mergeMessages = `INSERT OR IGNORE INTO ui_messages(account,jid,id,sender,sender_jid,body,stamp,outgoing,quote_id,quote_jid,quote_text) SELECT account,?,id,sender,sender_jid,body,stamp,outgoing,quote_id,quote_jid,quote_text FROM ui_messages WHERE account=? AND jid=?`
const mergePins = `INSERT INTO ui_history_pins(account,jid,pin) SELECT account,?,pin FROM ui_history_pins WHERE account=? AND jid=? ON CONFLICT(account,jid) DO UPDATE SET pin=max(ui_history_pins.pin,excluded.pin)`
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

// Reconcile previously stored aliases after mappings become available. Each
// pair is migrated atomically; the protocol store is never modified.
func (s Store) Reconcile(ctx context.Context) error {
	rows, err := s.DB.QueryContext(ctx, aliasPairs, s.Account)
	if err != nil {
		return err
	}
	var pairs [][2]string
	for rows.Next() {
		var p [2]string
		if err = rows.Scan(&p[0], &p[1]); err != nil {
			rows.Close()
			return err
		}
		pairs = append(pairs, p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, p := range pairs {
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		// A mapping may have changed since the scan; resolve it again in the transaction.
		target, err := Canonical(ctx, tx, p[0])
		if err == nil && target != p[0] {
			for _, query := range []string{mergeChat, mergeMessages, mergePins, mergeMedia, mergeReceipts, mergeReadState} {
				if _, err = tx.ExecContext(ctx, query, target, s.Account, p[0]); err != nil {
					break
				}
			}
			if err == nil {
				for _, query := range []string{deleteAliasMessages, deleteAliasChat, deleteAliasPins, deleteAliasMedia, deleteAliasReceipts, deleteAliasReadState} {
					if _, err = tx.ExecContext(ctx, query, s.Account, p[0]); err != nil {
						break
					}
				}
			}
		}
		if err != nil {
			tx.Rollback()
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Explicit refresh retries negative avatar entries without removing cached photos.
func (s Store) RetryMissingAvatars(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE ui_chats SET avatar_checked=0 WHERE account=? AND (avatar IS NULL OR length(avatar)=0) AND avatar_checked<>0`, s.Account)
	return err
}
