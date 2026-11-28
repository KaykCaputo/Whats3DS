package whatsapp

import (
	"context"

	"go.mau.fi/whatsmeow/types"
	"whats3ds/internal/inbox"
)

// RecoverLocalHistory runs after the current companion has authenticated.
// Distinct primary WhatsApp accounts never share inbox partitions.
func RecoverLocalHistory(ctx context.Context, s inbox.Store, current types.JID) error {
	owner := current.ToNonAD()
	if owner.IsEmpty() || owner.Server != types.DefaultUserServer {
		return nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT account FROM ui_chats WHERE account<>? ORDER BY account`, s.Account)
	if err != nil {
		return err
	}
	var sources []string
	for rows.Next() {
		var account string
		if err := rows.Scan(&account); err != nil {
			rows.Close()
			return err
		}
		jid, err := types.ParseJID(account)
		if err == nil && jid.ToNonAD() == owner {
			sources = append(sources, account)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, source := range sources {
		if err := s.RecoverCompanion(ctx, source); err != nil {
			return err
		}
	}
	return nil
}
