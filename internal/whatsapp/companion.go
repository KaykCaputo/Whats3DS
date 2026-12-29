package whatsapp

import (
	"context"

	"go.mau.fi/whatsmeow/types"
	"whats3ds/internal/inbox"
)

// RecoverLocalHistory runs after the current companion has authenticated.
// Distinct primary WhatsApp accounts never share inbox partitions.
func RecoverLocalHistory(ctx context.Context, s inbox.Store, current types.JID) error {
	owner, err := inbox.Canonical(ctx, s.DB, current.ToNonAD().String())
	if err != nil {
		return err
	}
	target, err := types.ParseJID(s.Account)
	if err != nil || target.IsEmpty() || current.IsEmpty() {
		return nil
	}
	identity, err := inbox.Canonical(ctx, s.DB, target.ToNonAD().String())
	if err != nil {
		return err
	}
	if identity != owner || (current.Server != types.DefaultUserServer && current.Server != types.HiddenUserServer) {
		return nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT account FROM ui_chats WHERE account<>?1 UNION SELECT account FROM ui_opened_photos WHERE account<>?1`, s.Account)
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
		sources = append(sources, account)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, source := range sources {
		jid, err := types.ParseJID(source)
		if err != nil || jid.IsEmpty() {
			continue
		}
		other, err := inbox.Canonical(ctx, s.DB, jid.ToNonAD().String())
		if err != nil {
			return err
		}
		if other != owner {
			continue
		}
		if err := s.RecoverCompanion(ctx, source); err != nil {
			return err
		}
	}
	return nil
}
