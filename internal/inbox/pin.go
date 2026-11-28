package inbox

import "context"

func (s Store) HistoryPin(ctx context.Context, jid string, pin uint32) error {
	j, err := Canonical(ctx, s.DB, jid)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO ui_history_pins(account,jid,pin) VALUES(?,?,?) ON CONFLICT(account,jid) DO UPDATE SET pin=excluded.pin`, s.Account, j, pin)
	return err
}
