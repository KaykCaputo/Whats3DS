package whatsapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"whats3ds/internal/inbox"
)

func supported(j types.JID) bool {
	return j.User != "" && (j.Server == "s.whatsapp.net" || j.Server == "lid" || j.Server == "g.us")
}
func name(c types.ContactInfo) (string, int) {
	for _, v := range []struct {
		s string
		r int
	}{{c.FullName, 4}, {c.FirstName, 4}, {c.BusinessName, 3}, {c.PushName, 2}} {
		if v.s != "" {
			return v.s, v.r
		}
	}
	return "", 0
}
func body(m *waE2E.Message) string {
	if m == nil {
		return ""
	}
	if t := m.GetConversation(); t != "" {
		return t
	}
	if t := m.GetExtendedTextMessage(); t != nil {
		return t.GetText()
	}
	if t := m.GetImageMessage(); t != nil {
		return "[Image] " + t.GetCaption()
	}
	if t := m.GetVideoMessage(); t != nil {
		return "[Video] " + t.GetCaption()
	}
	if m.GetAudioMessage() != nil {
		return "[Audio]"
	}
	if m.GetStickerMessage() != nil {
		return "[Sticker]"
	}
	if m.GetDocumentMessage() != nil {
		return "[Document]"
	}
	return ""
}
func save(ctx context.Context, s inbox.Store, q inbox.Execer, e *events.Message, live bool) error {
	if e == nil || !supported(e.Info.Chat) {
		return nil
	}
	j := e.Info.Chat.ToNonAD().String()
	sender := e.Info.PushName
	if sender == "" {
		sender = e.Info.Sender.User
	}
	if !e.Info.IsFromMe && !e.Info.IsGroup {
		if err := s.Name(ctx, q, j, e.Info.PushName, 2); err != nil {
			return err
		}
	}
	if err := s.Save(ctx, q, inbox.Message{JID: j, ID: e.Info.ID, Sender: sender, Body: body(e.Message), Stamp: e.Info.Timestamp.Unix(), Outgoing: e.Info.IsFromMe}, live); err != nil {
		return err
	}
	return captureMedia(ctx, s, q, e)
}

// AttachInbox registers before connection so early history and messages are not lost.
func AttachInbox(ctx context.Context, c *whatsmeow.Client, db *sql.DB, report func(error)) uint32 {
	return c.AddEventHandler(func(event any) {
		if ctx.Err() != nil || c.Store.ID == nil {
			return
		}
		s := inbox.Store{DB: db, Account: c.Store.ID.String()}
		var err error
		switch e := event.(type) {
		case *events.Message:
			err = transaction(ctx, db, func(tx *sql.Tx) error { return save(ctx, s, tx, e, true) })
		case *events.HistorySync:
			if e.Data == nil {
				return
			}
			contacts := e.Data.GetInlineContacts()
			for start := 0; start < len(contacts); start += 24 {
				err = transaction(ctx, db, func(tx *sql.Tx) error {
					for _, contact := range contacts[start:min(start+24, len(contacts))] {
						n := contact.GetFullName()
						rank := 4
						if n == "" {
							n = contact.GetFirstName()
						}
						if n == "" {
							n = contact.GetUsername()
							rank = 2
						}
						if n == "" {
							continue
						}
						for _, id := range []string{contact.GetPnJID(), contact.GetLidJID()} {
							jid, parseErr := types.ParseJID(id)
							if parseErr == nil && supported(jid) {
								if err := s.Name(ctx, tx, jid.ToNonAD().String(), n, rank); err != nil {
									return err
								}
							}
						}
					}
					return nil
				})
				if err != nil {
					break
				}
				runtime.Gosched()
			}
			if err != nil {
				break
			}
			names := e.Data.GetPushnames()
			for start := 0; start < len(names); start += 24 {
				end := min(start+24, len(names))
				err = transaction(ctx, db, func(tx *sql.Tx) error {
					for _, p := range names[start:end] {
						jid, parseErr := types.ParseJID(p.GetID())
						if parseErr == nil && supported(jid) {
							if err := s.Name(ctx, tx, jid.ToNonAD().String(), p.GetPushname(), 2); err != nil {
								return err
							}
						}
					}
					return nil
				})
				if err != nil {
					break
				}
				runtime.Gosched()
			}
			if err != nil {
				break
			}
			for _, conv := range e.Data.GetConversations() {
				jid, parseErr := types.ParseJID(conv.GetID())
				if parseErr != nil || !supported(jid) {
					continue
				}
				n, rank := conv.GetName(), 2
				if jid.Server == types.GroupServer && n != "" {
					rank = 4
				}
				if n == "" {
					n = conv.GetDisplayName()
				}
				if n == "" {
					n = conv.GetUsername()
				}
				if err = s.Name(ctx, db, jid.ToNonAD().String(), n, rank); err != nil {
					break
				}
				if conv.Pinned != nil {
					if err = s.HistoryPin(ctx, jid.ToNonAD().String(), conv.GetPinned()); err != nil {
						break
					}
				}
				// Release the single SQLite connection between small batches so
				// UI reads, protocol writes and outgoing messages can proceed.
				messages := conv.GetMessages()
				for start := 0; start < len(messages); start += 24 {
					end := min(start+24, len(messages))
					err = transaction(ctx, db, func(tx *sql.Tx) error {
						for _, hm := range messages[start:end] {
							if hm.GetMessage() == nil {
								continue
							}
							msg, parseErr := c.ParseWebMessage(jid, hm.GetMessage())
							if parseErr == nil {
								if err := save(ctx, s, tx, msg, false); err != nil {
									return err
								}
							}
						}
						return nil
					})
					if err != nil {
						break
					}
					runtime.Gosched()
				}
				if err != nil {
					break
				}
			}

		case *events.PushName:
			if supported(e.JID) {
				err = s.Name(ctx, db, e.JID.ToNonAD().String(), e.NewPushName, 2)
			}
		case *events.Contact:
			if supported(e.JID) && e.Action != nil {
				n := e.Action.GetFullName()
				if n == "" {
					n = e.Action.GetFirstName()
				}
				err = s.Name(ctx, db, e.JID.ToNonAD().String(), n, 4)
			}
		case *events.BusinessName:
			if supported(e.JID) {
				err = s.Name(ctx, db, e.JID.ToNonAD().String(), e.NewBusinessName, 3)
			}
		case *events.Picture:
			if supported(e.JID) {
				err = s.SetAvatar(ctx, e.JID.ToNonAD().String(), nil, 0)
			}
		}
		if err != nil && ctx.Err() == nil {
			report(fmt.Errorf("inbox storage: %w", err))
		}
	})
}
func transaction(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
func SyncContacts(ctx context.Context, _ *whatsmeow.Client, s inbox.Store) error {
	// Read the pinned Whatsmeow contact table in small pages, instead of
	// duplicating the entire address book in the Go heap and protocol cache.
	after := ""
	for {
		rows, err := s.DB.QueryContext(ctx, `SELECT their_jid,COALESCE(full_name,''),COALESCE(first_name,''),COALESCE(business_name,''),COALESCE(push_name,'') FROM whatsmeow_contacts WHERE our_jid=? AND their_jid>? ORDER BY their_jid LIMIT 24`, s.Account, after)
		if err != nil {
			return err
		}
		type entry struct {
			jid  string
			info types.ContactInfo
		}
		batch := make([]entry, 0, 24)
		for rows.Next() {
			var e entry
			if err = rows.Scan(&e.jid, &e.info.FullName, &e.info.FirstName, &e.info.BusinessName, &e.info.PushName); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, e)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		err = transaction(ctx, s.DB, func(tx *sql.Tx) error {
			for _, e := range batch {
				jid, err := types.ParseJID(e.jid)
				if err != nil || !supported(jid) {
					continue
				}
				n, r := name(e.info)
				if err := s.Name(ctx, tx, jid.ToNonAD().String(), n, r); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		after = batch[len(batch)-1].jid
		runtime.Gosched()
	}
}
func SyncGroups(ctx context.Context, c *whatsmeow.Client, s inbox.Store) error {
	groups, err := c.GetJoinedGroups(ctx)
	if err != nil {
		return err
	}
	return transaction(ctx, s.DB, func(tx *sql.Tx) error {
		for _, g := range groups {
			if err := s.Name(ctx, tx, g.JID.String(), g.Name, 4); err != nil {
				return err
			}
		}
		return nil
	})
}

var ErrLocalAfterSend = errors.New("sent, but local storage failed")

func Send(ctx context.Context, c *whatsmeow.Client, s inbox.Store, jid, text string) error {
	j, err := types.ParseJID(jid)
	if err != nil || !supported(j) {
		return fmt.Errorf("invalid recipient")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("empty message")
	}
	if !c.IsLoggedIn() {
		return fmt.Errorf("not connected")
	}
	res, err := c.SendMessage(ctx, j, &waE2E.Message{Conversation: &text})
	if err != nil {
		return err
	}
	err = transaction(ctx, s.DB, func(tx *sql.Tx) error {
		return s.Save(ctx, tx, inbox.Message{JID: jid, ID: res.ID, Body: text, Sender: "You", Stamp: res.Timestamp.Unix(), Outgoing: true}, false)
	})
	if err != nil {
		return fmt.Errorf("%w: %v", ErrLocalAfterSend, err)
	}
	return nil
}
