package whatsapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"whats3ds/internal/inbox"
)

func supported(j types.JID) bool {
	return j.User != "" && (j.Server == "s.whatsapp.net" || j.Server == "lid" || j.Server == "g.us")
}

// StarMessage builds a patch from the saved message identity. Group messages
// need their actual participant instead of the group's JID in the star index.
func StarMessage(ctx context.Context, c *whatsmeow.Client, s inbox.Store, key inbox.MediaKey) error {
	chat, err := types.ParseJID(key.JID)
	if err != nil || !supported(chat) || key.ID == "" {
		return errors.New("message unavailable")
	}
	var outgoing bool
	var participant string
	if err := s.DB.QueryRowContext(ctx, `SELECT outgoing,sender_jid FROM ui_messages
WHERE account=? AND jid=? AND id=?`, s.Account, key.JID, key.ID).Scan(&outgoing, &participant); err != nil {
		return err
	}
	sender := chat
	if chat.Server == types.GroupServer && !outgoing {
		sender, err = types.ParseJID(participant)
		if err != nil || !supported(sender) {
			return errors.New("message sender unavailable")
		}
	}
	return c.SendAppState(ctx, appstate.BuildStar(chat, sender, key.ID, outgoing, true))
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
		if seconds := t.GetSeconds(); seconds > 0 {
			return fmt.Sprintf("[Video] %d:%02d %s", seconds/60, seconds%60, t.GetCaption())
		}
		return "[Video] " + t.GetCaption()
	}
	if audio := m.GetAudioMessage(); audio != nil {
		if audio.GetPTT() {
			return fmt.Sprintf("[Voice message] %ds", audio.GetSeconds())
		}
		return fmt.Sprintf("[Audio file] %ds", audio.GetSeconds())
	}
	if m.GetStickerMessage() != nil {
		return "[Sticker]"
	}
	if m.GetDocumentMessage() != nil {
		return "[Document]"
	}
	return ""
}
func revokedMessageID(message *waE2E.Message) string {
	protocol := message.GetProtocolMessage()
	if protocol != nil && protocol.Type != nil && protocol.GetType() == waE2E.ProtocolMessage_REVOKE {
		return protocol.GetKey().GetID()
	}
	return ""
}

func save(ctx context.Context, s inbox.Store, q inbox.Execer, device *store.Device, e *events.Message, live bool, inserted *string) error {
	if e == nil || !supported(e.Info.Chat) {
		return nil
	}
	j, err := inbox.Canonical(ctx, q, e.Info.Chat.ToNonAD().String())
	if err != nil {
		return err
	}
	if id := revokedMessageID(e.Message); id != "" {
		return s.ApplyDeletion(ctx, q, j, id, e.Info.Timestamp.Unix())
	}
	deleted, err := s.MessageDeleted(ctx, q, j, e.Info.ID, e.Info.Timestamp.Unix())
	if err != nil || deleted {
		return err
	}

	if !e.Info.IsFromMe && !e.Info.IsGroup {
		if err := s.Name(ctx, q, j, e.Info.PushName, 2); err != nil {
			return err
		}
	}
	created, err := s.SaveNew(ctx, q, inboxMessage(j, device, e), live)
	if err != nil {
		return err
	}
	if created && inserted != nil {
		*inserted = j
	}
	if err := captureMedia(ctx, s, q, e, false); err != nil {
		return err
	}
	if sticker := e.Message.GetStickerMessage(); (live || e.Info.IsFromMe) && sticker != nil && !e.Info.Timestamp.IsZero() {
		return storeRecentSticker(ctx, s, q, sticker, e.Info.Timestamp.UnixMilli())
	}
	return nil
}

func inboxMessage(jid string, device *store.Device, e *events.Message) inbox.Message {
	sender := e.Info.PushName
	if sender == "" {
		sender = e.Info.Sender.User
	}
	var senderJID string
	if e.Info.IsGroup && supported(e.Info.Sender) {
		senderJID = e.Info.Sender.ToNonAD().String()
	}
	m := inbox.Message{JID: jid, ID: e.Info.ID, Sender: sender, SenderJID: senderJID, Body: messageBody(e), Stamp: e.Info.Timestamp.Unix(), Outgoing: e.Info.IsFromMe}
	if isViewOnce(e) {
		return m
	}
	info := e.Message.GetExtendedTextMessage().GetContextInfo()
	quoted := info.GetQuotedMessage()
	text := quoted.GetConversation()
	if text == "" {
		text = quoted.GetExtendedTextMessage().GetText()
	}
	if text == "" {
		return m
	}
	m.QuoteText = strings.Join(strings.Fields(inbox.Limit(strings.TrimSpace(text), inbox.ViewQuote-1)), " ")
	m.QuoteID = inbox.Limit(info.GetStanzaID(), 128)
	if author, err := types.ParseJID(info.GetParticipant()); err == nil && supported(author) && author.Server != types.GroupServer {
		author = author.ToNonAD()
		if author == device.GetJID().ToNonAD() || author == device.GetLID().ToNonAD() {
			m.QuoteJID = inbox.QuoteSelf
		} else {
			m.QuoteJID = inbox.Limit(author.String(), 120)
		}
	}
	return m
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

func deleteConversation(ctx context.Context, s inbox.Store, jid types.JID, messages *waSyncAction.SyncActionMessageRange, at time.Time) error {
	stamp := max(messages.GetLastMessageTimestamp(), messages.GetLastSystemMessageTimestamp())
	if stamp <= 0 {
		stamp = at.Unix()
	}
	if !supported(jid) || stamp <= 0 {
		return nil
	}
	return transaction(ctx, s.DB, func(tx *sql.Tx) error {
		return s.ApplyDeletion(ctx, tx, jid.ToNonAD().String(), "", stamp)
	})
}

func incoming(e *events.Message) bool {
	return !e.Info.IsFromMe && supported(e.Info.Chat) && revokedMessageID(e.Message) == "" && messageBody(e) != ""
}

// AttachInbox registers before connection so early history and messages are not lost.
func AttachInbox(ctx context.Context, c *whatsmeow.Client, db *sql.DB, once *OncePhotos, report func(error), arrived func(string, *events.Message, time.Time, time.Duration)) uint32 {
	var stickerHistoryMu sync.Mutex
	var stickerNotification *waE2E.HistorySyncNotification
	var stickerAccount string
	var favoriteOffset int
	return c.AddEventHandlerWithSuccessStatus(func(event any) bool {
		if ctx.Err() != nil || c.Store.ID == nil {
			return true
		}
		s := inbox.Store{DB: db, Account: c.Store.ID.String()}
		var err error
		switch e := event.(type) {
		case *events.Message:
			if !e.Info.Timestamp.IsZero() && e.Info.Timestamp.Unix() < inbox.HistoryCutoff(time.Now()) {
				return true
			}
			started := time.Now()
			wait := db.Stats().WaitDuration
			once.Remember(e)
			var inserted string
			err = transaction(ctx, db, func(tx *sql.Tx) error {
				inserted = ""
				return save(ctx, s, tx, c.Store, e, true, &inserted)
			})
			if err == nil && inserted != "" && arrived != nil && incoming(e) {
				arrived(inserted, e, started, db.Stats().WaitDuration-wait)
			}
		case *events.AppState:
			if len(e.Index) >= 2 && e.Index[0] == appstate.IndexFavoriteSticker {
				err = applyStickerFavorite(ctx, s, e.Index[1], e.GetStickerAction(), e.GetTimestamp())
			} else if len(e.Index) >= 2 && e.Index[0] == appstate.IndexRemoveRecentSticker {
				err = removeRecentSticker(ctx, s, db, e.GetRemoveRecentStickerAction().GetLastStickerSentTS())
			}
		case *events.HistorySync:
			if e.Data == nil {
				return true
			}
			cutoff := inbox.HistoryCutoff(time.Now())
			if len(e.Data.GetFavoriteStickers()) > 0 || len(e.Data.GetRecentStickers()) > 0 {
				fmt.Printf("Sticker catalog history: favorites=%d recent=%d\n", len(e.Data.GetFavoriteStickers()), len(e.Data.GetRecentStickers()))
				stickerHistoryMu.Lock()
				if e.Notification == nil || e.Notification != stickerNotification || stickerAccount != s.Account {
					stickerNotification, stickerAccount, favoriteOffset = e.Notification, s.Account, 0
				}
				err = transaction(ctx, db, func(tx *sql.Tx) error {
					return importPhoneStickers(ctx, s, tx, e.Data, favoriteOffset)
				})
				if err == nil {
					favoriteOffset += len(e.Data.GetFavoriteStickers())
				}
				stickerHistoryMu.Unlock()
				if err != nil {
					break
				}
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
				for start, batch := 0, 24; ; {
					end := min(start+batch, len(messages))
					err = transaction(ctx, db, func(tx *sql.Tx) error {
						thread, err := inbox.Canonical(ctx, tx, jid.ToNonAD().String())
						if err != nil {
							return err
						}
						historyStamp := int64(conv.GetLastMsgTimestamp())
						if historyStamp == 0 {
							historyStamp = int64(conv.GetConversationTimestamp())
						}
						var latest int64
						var pushName string
						for _, hm := range messages[start:end] {
							item := hm.GetMessage()
							if item == nil || int64(item.GetMessageTimestamp()) < cutoff {
								continue
							}
							if item.GetMessageStubType() == waWeb.WebMessageInfo_REVOKE {
								if id := item.GetKey().GetID(); id != "" {
									if err := s.ApplyDeletion(ctx, tx, thread, id, int64(item.GetMessageTimestamp())); err != nil {
										return err
									}
								}
								continue
							}
							event, err := c.ParseWebMessage(jid, item)
							if err != nil {
								continue
							}
							if !event.Info.IsFromMe && !event.Info.IsGroup && event.Info.PushName != "" {
								pushName = event.Info.PushName
							}
							if id := revokedMessageID(event.Message); id != "" {
								if err := s.ApplyDeletion(ctx, tx, thread, id, event.Info.Timestamp.Unix()); err != nil {
									return err
								}
								continue
							}
							message := inboxMessage(thread, c.Store, event)
							deleted, err := s.MessageDeleted(ctx, tx, thread, message.ID, message.Stamp)
							if err != nil {
								return err
							}
							if deleted {
								continue
							}
							if _, err := s.InsertMessage(ctx, tx, message); err != nil {
								return err
							}
							if message.Body != "" {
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
							if err := captureMedia(ctx, s, tx, event, true); err != nil {
								return err
							}
						}
						deleted, err := s.MessageDeleted(ctx, tx, thread, "", historyStamp)
						if err != nil {
							return err
						}
						if deleted && latest == 0 {
							return nil
						}
						if err := s.Name(ctx, tx, thread, n, rank); err != nil {
							return err
						}
						if start == 0 && !deleted && conv.Pinned != nil {
							if err := s.SaveHistoryPin(ctx, tx, thread, conv.GetPinned()); err != nil {
								return err
							}
						}
						if pushName != "" && rank < 4 {
							if err := s.Name(ctx, tx, thread, pushName, 2); err != nil {
								return err
							}
						}
						if start == 0 && !deleted && historyStamp >= cutoff && e.Data.GetSyncType() != waHistorySync.HistorySync_ON_DEMAND &&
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
					if errors.Is(err, inbox.ErrStorageMemory) && end-start > 1 {
						batch = (end - start) / 2
						continue
					}
					runtime.Gosched()
					if err != nil || end == len(messages) {
						break
					}
					start = end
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
				runtime.Gosched()
			}
			if err != nil {
				break
			}

		case *events.DeleteChat:
			err = deleteConversation(ctx, s, e.JID, e.Action.GetMessageRange(), e.Timestamp)
		case *events.ClearChat:
			err = deleteConversation(ctx, s, e.JID, e.Action.GetMessageRange(), e.Timestamp)
		case *events.DeleteForMe:
			if supported(e.ChatJID) && e.MessageID != "" {
				err = transaction(ctx, db, func(tx *sql.Tx) error {
					return s.ApplyDeletion(ctx, tx, e.ChatJID.ToNonAD().String(), e.MessageID, e.Timestamp.Unix())
				})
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
		case *events.GroupInfo:
			if supported(e.JID) && e.Name != nil {
				err = s.Name(ctx, db, e.JID.String(), e.Name.Name, 4)
			}
		case *events.JoinedGroup:
			if supported(e.JID) {
				err = s.Name(ctx, db, e.JID.String(), e.GroupName.Name, 4)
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
	err := transactionOnce(ctx, db, fn)
	for _, delay := range []time.Duration{40 * time.Millisecond, 100 * time.Millisecond} {
		if !errors.Is(err, inbox.ErrStorageMemory) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		err = transactionOnce(ctx, db, fn)
	}
	return err
}

func transactionOnce(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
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

var ErrLocalAfterSend = errors.New("sent, but local storage failed")

var ErrReplyUnavailable = errors.New("message unavailable")

func outgoingText(ctx context.Context, s inbox.Store, device *store.Device, chat types.JID, text, replyID string) (*waE2E.Message, inbox.Message, error) {
	local := inbox.Message{JID: chat.String(), Body: text, Sender: "You", Outgoing: true}
	if replyID == "" {
		return &waE2E.Message{Conversation: &text}, local, nil
	}
	var mine bool
	var participant, body string
	err := s.DB.QueryRowContext(ctx, `SELECT outgoing,sender_jid,substr(body,1,?) FROM ui_messages
WHERE account=? AND jid=? AND id=?`, inbox.ViewQuote-1, s.Account, local.JID, replyID).Scan(&mine, &participant, &body)
	if err != nil || body == "" || body == ViewOncePhoto || body == "[View-once media]" {
		return nil, local, ErrReplyUnavailable
	}
	author := chat.ToNonAD()
	if mine {
		author = device.GetJID().ToNonAD()
		if chat.Server == types.HiddenUserServer && !device.GetLID().IsEmpty() {
			author = device.GetLID().ToNonAD()
		}
	} else if chat.Server == types.GroupServer {
		author, err = types.ParseJID(participant)
		author = author.ToNonAD()
	}
	if err != nil || !supported(author) || author.Server == types.GroupServer {
		return nil, local, ErrReplyUnavailable
	}
	participant = author.String()
	local.QuoteID, local.QuoteJID = replyID, participant
	if mine {
		local.QuoteJID = inbox.QuoteSelf
	}
	local.QuoteText = inbox.Limit(strings.Join(strings.Fields(body), " "), inbox.ViewQuote-1)
	info := &waE2E.ContextInfo{StanzaID: &replyID, Participant: &participant, QuotedMessage: &waE2E.Message{Conversation: &body}}
	return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &text, ContextInfo: info}}, local, nil
}

func Send(ctx context.Context, c *whatsmeow.Client, s inbox.Store, jid, text, replyID string) error {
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
	message, local, err := outgoingText(ctx, s, c.Store, j, text, replyID)
	if err != nil {
		return err
	}
	res, err := c.SendMessage(ctx, j, message)
	if err != nil {
		return err
	}
	err = transaction(ctx, s.DB, func(tx *sql.Tx) error {
		local.ID, local.Stamp = res.ID, res.Timestamp.Unix()
		return s.Save(ctx, tx, local, false)
	})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrLocalAfterSend, err)
	}
	return nil
}
