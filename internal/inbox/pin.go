package inbox

import "context"

func (s Store) SaveHistoryPin(ctx context.Context, q Execer, jid string, pin uint32) error {
	jid, err := Canonical(ctx, q, jid)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO ui_history_pins(account,jid,pin) VALUES(?,?,?) ON CONFLICT(account,jid) DO UPDATE SET pin=excluded.pin`, s.Account, jid, pin)
	return err
}

func (s Store) ApplyPin(ctx context.Context, jid string, pinned bool, stamp int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	jid, err = Canonical(ctx, tx, jid)
	if err != nil {
		return err
	}
	if pinned {
		if err := s.Name(ctx, tx, jid, "", 0); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ui_pin_overrides(account,jid,pinned,stamp) VALUES(?,?,?,?)
ON CONFLICT(account,jid) DO UPDATE SET pinned=excluded.pinned,stamp=excluded.stamp
WHERE excluded.stamp>ui_pin_overrides.stamp OR (excluded.stamp=ui_pin_overrides.stamp AND excluded.pinned<ui_pin_overrides.pinned)`, s.Account, jid, pinned, stamp)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s Store) PinsSynced(ctx context.Context) (bool, error) {
	var synced bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ui_pin_sync WHERE account=?)`, s.Account).Scan(&synced)
	return synced, err
}

func (s Store) MarkPinsSynced(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO ui_pin_sync (account) VALUES (?)`, s.Account)
	return err
}

func (s Store) ContactsSynced(ctx context.Context) (bool, error) {
	var synced bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ui_contact_sync WHERE account=?)`, s.Account).Scan(&synced)
	return synced, err
}

func (s Store) MarkContactsSynced(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO ui_contact_sync (account) VALUES (?)`, s.Account)
	return err
}
