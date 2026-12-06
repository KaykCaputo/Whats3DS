package whatsapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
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

	if !e.Info.IsFromMe && !e.Info.IsGroup {
		if err := s.Name(ctx, q, j, e.Info.PushName, 2); err != nil {
			return err
		}
	}
	if err := s.Save(ctx, q, inboxMessage(j, e), live); err != nil {
		return err
	}
	return captureMedia(ctx, s, q, e)
}

func inboxMessage(jid string, e *events.Message) inbox.Message {
	sender := e.Info.PushName
	if sender == "" {
		sender = e.Info.Sender.User
	}
	var senderJID string
	if e.Info.IsGroup && supported(e.Info.Sender) {
		senderJID = e.Info.Sender.ToNonAD().String()
	}
	return inbox.Message{JID: jid, ID: e.Info.ID, Sender: sender, SenderJID: senderJID, Body: messageBody(e), Stamp: e.Info.Timestamp.Unix(), Outgoing: e.Info.IsFromMe}
}

func messageBody(e *events.Message) string {
	if isViewOnce(e) {
		if e.Message.GetImageMessage() != nil {
			return ViewOncePhoto
		}
		return "[View-once media]"
	}
	return body(e.Message)
}

// AttachInbox registers before connection so early history and messages are not lost.
func AttachInbox(ctx context.Context, c *whatsmeow.Client, db *sql.DB, once *OncePhotos, report func(error)) uint32 {
	return c.AddEventHandlerWithSuccessStatus(func(event any) bool {
		if ctx.Err() != nil || c.Store.ID == nil {
			return true
		}
		s := inbox.Store{DB: db, Account: c.Store.ID.String()}
		var err error
		switch e := event.(type) {
		case *events.Message:
			once.Remember(e)
			// Keep the decrypted event alive for a retry if storage is briefly busy.
			for attempt := 0; attempt < 2; attempt++ {
				err = transaction(ctx, db, func(tx *sql.Tx) error { return save(ctx, s, tx, e, true) })
				if err == nil || ctx.Err() != nil || attempt == 1 {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
		case *events.HistorySync:
			if e.Data == nil {
				return true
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
				time.Sleep(time.Millisecond)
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
				// Name, pin, and the first messages share a transaction. Resolve
				// the conversation once per batch in case an alias arrived.
				messages := conv.GetMessages()
				for start := 0; start == 0 || start < len(messages); start += 24 {
					end := min(start+24, len(messages))
					err = transaction(ctx, db, func(tx *sql.Tx) error {
						thread, err := inbox.Canonical(ctx, tx, jid.ToNonAD().String())
						if err != nil {
							return err
						}
						if err = s.Name(ctx, tx, thread, n, rank); err != nil {
							return err
						}
						if start == 0 && conv.Pinned != nil {
							if err = s.SaveHistoryPin(ctx, tx, thread, conv.GetPinned()); err != nil {
								return err
							}
						}
						latest := int64(conv.GetLastMsgTimestamp())
						if latest == 0 {
							latest = int64(conv.GetConversationTimestamp())
						}
						historyStamp := latest
						var pushName string
						for _, hm := range messages[start:end] {
							if hm.GetMessage() == nil {
								continue
							}
							event, err := c.ParseWebMessage(jid, hm.GetMessage())
							if err != nil {
								continue
							}
							if !event.Info.IsFromMe && !event.Info.IsGroup && event.Info.PushName != "" {
								pushName = event.Info.PushName
							}
							message := inboxMessage(thread, event)
							inserted, err := s.InsertMessage(ctx, tx, message)
							if err != nil {
								return err
							}
							if inserted {
								latest = max(latest, message.Stamp)
							}
							if message.Outgoing && hm.GetMessage().Status != nil {
								var state inbox.ReceiptState
								switch hm.GetMessage().GetStatus() {
								case waWeb.WebMessageInfo_DELIVERY_ACK:
									state = inbox.ReceiptDelivered
								case waWeb.WebMessageInfo_READ, waWeb.WebMessageInfo_PLAYED:
									state = inbox.ReceiptRead
								}
								if state != 0 {
									if err = s.SaveReceipt(ctx, tx, thread, message.ID, state); err != nil {
										return err
									}
								}
							}
							if err := captureMedia(ctx, s, tx, event); err != nil {
								return err
							}
						}
						if pushName != "" && rank < 4 {
							if err := s.Name(ctx, tx, thread, pushName, 2); err != nil {
								return err
							}
						}
						if start == 0 && e.Data.GetSyncType() != waHistorySync.HistorySync_ON_DEMAND &&
							(conv.UnreadCount != nil || conv.GetMarkedAsUnread()) {
							unread := int(min(conv.GetUnreadCount(), 255))
							if conv.GetMarkedAsUnread() {
								unread = max(unread, 1)
							}
							if err := s.ApplyHistoryUnread(ctx, tx, thread, historyStamp, unread); err != nil {
								return err
							}
						}
						if latest > 0 {
							return s.UpdateChat(ctx, tx, thread, latest, 0)
						}
						return nil
					})
					if err != nil {
						break
					}
					time.Sleep(time.Millisecond)
				}
				if err != nil {
					break
				}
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
				time.Sleep(time.Millisecond)
			}
			if err != nil {
				break
			}

		case *events.Pin:
			if supported(e.JID) && e.Action != nil {
				err = s.ApplyPin(ctx, e.JID.ToNonAD().String(), e.Action.GetPinned(), e.Timestamp.Unix())
			}
		case *events.MarkChatAsRead:
			if supported(e.JID) && e.Action.GetRead() {
				stamp := e.Action.GetMessageRange().GetLastMessageTimestamp()
				if stamp <= 0 && !e.Timestamp.IsZero() {
					stamp = e.Timestamp.Unix()
				}
				err = transaction(ctx, db, func(tx *sql.Tx) error {
					chat, err := inbox.Canonical(ctx, tx, e.JID.ToNonAD().String())
					if err != nil {
						return err
					}
					return s.ReadThrough(ctx, tx, chat, stamp)
				})
			}
		case *events.Receipt:
			if e.IsFromMe && (e.Type == types.ReceiptTypePlayed || e.Type == types.ReceiptTypePlayedSelf) {
				for _, id := range e.MessageIDs {
					once.Forget(id)
					if _, err = s.MarkOnceOpened(ctx, id); err != nil {
						break
					}
				}
				break
			}
			if supported(e.Chat) && (e.Type == types.ReceiptTypeReadSelf || (e.IsFromMe && e.Type == types.ReceiptTypeRead)) {
				err = transaction(ctx, db, func(tx *sql.Tx) error {
					chat, err := inbox.Canonical(ctx, tx, e.Chat.ToNonAD().String())
					if err != nil {
						return err
					}
					return s.ReadByMessageIDs(ctx, tx, chat, e.MessageIDs)
				})
				break
			}
			if e.IsFromMe || !supported(e.Chat) || e.IsGroup {
				break
			}
			var state inbox.ReceiptState
			switch e.Type {
			case types.ReceiptTypeDelivered:
				state = inbox.ReceiptDelivered
			case types.ReceiptTypeRead, types.ReceiptTypePlayed:
				state = inbox.ReceiptRead
			default:
				break
			}
			if state != 0 {
				err = transaction(ctx, db, func(tx *sql.Tx) error {
					chat, err := inbox.Canonical(ctx, tx, e.Chat.ToNonAD().String())
					if err != nil {
						return err
					}
					for _, id := range e.MessageIDs {
						if err := s.SaveReceipt(ctx, tx, chat, id, state); err != nil {
							return err
						}
					}
					return nil
				})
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
		switch event.(type) {
		case *events.HistorySync, *events.Message:
			return err == nil
		default:
			return true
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
