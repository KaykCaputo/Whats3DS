package inbox

import "context"

// ApplyHistoryUnread imports one chat snapshot. History batches can repeat
// the same metadata and can arrive after newer messages or a local read.
func (s Store) ApplyHistoryUnread(ctx context.Context, q Execer, jid string, stamp int64, unread int) error {
	if stamp <= 0 {
		return nil
	}
	if unread == 0 {
		return s.ReadThrough(ctx, q, jid, stamp)
	}
	result, err := q.ExecContext(ctx, `INSERT INTO ui_read_state(account,jid,history_at) VALUES(?,?,?)
ON CONFLICT(account,jid) DO UPDATE SET history_at=excluded.history_at
WHERE excluded.history_at>max(ui_read_state.history_at,ui_read_state.read_through)`, s.Account, jid, stamp)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	_, err = q.ExecContext(ctx, `UPDATE ui_chats SET unread=? WHERE account=? AND jid=? AND updated<=?`, unread, s.Account, jid, stamp)
	return err
}

// ReadThrough clears unread messages up to the acknowledged timestamp and
// leaves newer messages unread. Call it inside the caller's transaction.
func (s Store) ReadThrough(ctx context.Context, q Execer, jid string, stamp int64) error {
	if stamp <= 0 {
		return nil
	}
	result, err := q.ExecContext(ctx, `INSERT INTO ui_read_state(account,jid,read_through) VALUES(?,?,?)
ON CONFLICT(account,jid) DO UPDATE SET read_through=excluded.read_through
WHERE excluded.read_through>ui_read_state.read_through`, s.Account, jid, stamp)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	_, err = q.ExecContext(ctx, `UPDATE ui_chats SET unread=min(unread,(
SELECT count(*) FROM (SELECT 1 FROM ui_messages WHERE account=?1 AND jid=?2 AND stamp>?3 AND outgoing=0 LIMIT 255)))
WHERE account=?1 AND jid=?2 AND unread>0`, s.Account, jid, stamp)
	return err
}

// Read marks the currently stored conversation as read on the console.
func (s Store) Read(ctx context.Context, jid string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var stamp int64
	err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT updated FROM ui_chats WHERE account=? AND jid=?),0)`, s.Account, jid).Scan(&stamp)
	if err != nil {
		return err
	}
	if err := s.ReadThrough(ctx, tx, jid, stamp); err != nil {
		return err
	}
	return tx.Commit()
}

// ReadByMessageIDs applies read receipts sent by another linked device.
func (s Store) ReadByMessageIDs(ctx context.Context, q Execer, jid string, ids []string) error {
	var latest int64
	for _, id := range ids {
		var stamp int64
		err := q.QueryRowContext(ctx, `SELECT COALESCE((SELECT stamp FROM ui_messages WHERE account=? AND jid=? AND id=? AND outgoing=0),0)`, s.Account, jid, id).Scan(&stamp)
		if err != nil {
			return err
		}
		latest = max(latest, stamp)
	}
	return s.ReadThrough(ctx, q, jid, latest)
}
