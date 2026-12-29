package inbox

import "context"

type ReceiptState uint8

const (
	ReceiptDelivered ReceiptState = 1
	ReceiptRead      ReceiptState = 2
	// ReceiptSending is only drawn, never stored.
	ReceiptSending ReceiptState = 3
)

func (s Store) SaveReceipt(ctx context.Context, q Execer, jid, id string, state ReceiptState) error {
	_, err := q.ExecContext(ctx, `INSERT INTO ui_receipts(account,jid,id,state) VALUES(?,?,?,?)
ON CONFLICT(account,jid,id) DO UPDATE SET state=excluded.state WHERE excluded.state>ui_receipts.state`, s.Account, jid, id, state)
	return err
}

func (s Store) OnceOpened(ctx context.Context, id string) (bool, error) {
	var used bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ui_opened_photos WHERE account=? AND id=?)`, s.Account, id).Scan(&used)
	return used, err
}

func (s Store) MarkOnceOpened(ctx context.Context, id string) (bool, error) {
	r, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO ui_opened_photos(account,id) VALUES(?,?)`, s.Account, id)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n != 0, err
}
