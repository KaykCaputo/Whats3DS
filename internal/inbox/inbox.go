// Package inbox persists the local, account-scoped messaging view.
package inbox

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const Schema = `CREATE TABLE IF NOT EXISTS ui_chats (account TEXT NOT NULL, jid TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', rank INTEGER NOT NULL DEFAULT 0, updated INTEGER NOT NULL DEFAULT 0, unread INTEGER NOT NULL DEFAULT 0, avatar BLOB, avatar_checked INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(account,jid));
CREATE TABLE IF NOT EXISTS ui_messages (account TEXT NOT NULL, jid TEXT NOT NULL, id TEXT NOT NULL, sender TEXT NOT NULL, sender_jid TEXT NOT NULL DEFAULT '', quote_id TEXT NOT NULL DEFAULT '', quote_jid TEXT NOT NULL DEFAULT '', quote_text TEXT NOT NULL DEFAULT '', body TEXT NOT NULL, stamp INTEGER NOT NULL, outgoing INTEGER NOT NULL, PRIMARY KEY(account,jid,id));
CREATE INDEX IF NOT EXISTS ui_messages_order ON ui_messages(account,jid,stamp DESC,id DESC);
CREATE INDEX IF NOT EXISTS ui_messages_expiration ON ui_messages(stamp);
CREATE TABLE IF NOT EXISTS ui_favorite_stickers (account TEXT NOT NULL, hash BLOB NOT NULL, descriptor BLOB, position INTEGER NOT NULL DEFAULT 0, action_stamp INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(account,hash));
CREATE TABLE IF NOT EXISTS ui_sticker_catalog_sync (account TEXT PRIMARY KEY, version INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS ui_recent_stickers (account TEXT NOT NULL, hash BLOB NOT NULL, descriptor BLOB NOT NULL, stamp INTEGER NOT NULL, PRIMARY KEY(account,hash));
CREATE INDEX IF NOT EXISTS ui_sticker_recency ON ui_recent_stickers(account,stamp DESC,hash);
CREATE TABLE IF NOT EXISTS ui_history_pins (account TEXT NOT NULL, jid TEXT NOT NULL, pin INTEGER NOT NULL, PRIMARY KEY(account,jid));
CREATE TABLE IF NOT EXISTS ui_companion_recovery (account TEXT NOT NULL,source TEXT NOT NULL,PRIMARY KEY(account,source));
CREATE TABLE IF NOT EXISTS ui_contact_sync (account TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS ui_pin_sync (account TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS ui_pin_overrides (account TEXT NOT NULL,jid TEXT NOT NULL,pinned INTEGER NOT NULL,stamp INTEGER NOT NULL,PRIMARY KEY(account,jid));
CREATE TABLE IF NOT EXISTS ui_opened_photos (account TEXT NOT NULL,id TEXT NOT NULL,PRIMARY KEY(account,id));
CREATE TABLE IF NOT EXISTS ui_receipts (account TEXT NOT NULL,jid TEXT NOT NULL,id TEXT NOT NULL,state INTEGER NOT NULL,PRIMARY KEY(account,jid,id));
CREATE TABLE IF NOT EXISTS ui_read_state (account TEXT NOT NULL,jid TEXT NOT NULL,read_through INTEGER NOT NULL DEFAULT 0,history_at INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(account,jid));
CREATE TABLE IF NOT EXISTS ui_deletions (account TEXT NOT NULL,jid TEXT NOT NULL,id TEXT NOT NULL,stamp INTEGER NOT NULL,PRIMARY KEY(account,jid,id));
CREATE TABLE IF NOT EXISTS ui_deletion_sync (account TEXT PRIMARY KEY);
CREATE INDEX IF NOT EXISTS ui_positive_history_pins ON ui_history_pins(account,jid) WHERE pin>0;
CREATE INDEX IF NOT EXISTS ui_positive_pin_overrides ON ui_pin_overrides(account,jid) WHERE pinned;
CREATE INDEX IF NOT EXISTS ui_positive_chat_settings ON whatsmeow_chat_settings(our_jid,chat_jid) WHERE pinned;
CREATE INDEX IF NOT EXISTS ui_archived_chat_settings ON whatsmeow_chat_settings(our_jid,chat_jid) WHERE archived;
CREATE TABLE IF NOT EXISTS ui_clock (id INTEGER PRIMARY KEY CHECK(id=1),zone INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ui_chats_order ON ui_chats(account,updated DESC,jid);`

type Store struct {
	DB      *sql.DB
	Account string
}

const HistoryRetentionDays = 30

// HistoryCutoff returns the earliest date to retain in the local inbox.
func HistoryCutoff(now time.Time) int64 {
	return now.AddDate(0, 0, -HistoryRetentionDays).Unix()
}

// ErrStorageMemory indicates that SQLite could not allocate memory.
var ErrStorageMemory = errors.New("SQLite ran out of memory")

type Chat struct {
	JID, Name string
	Unread    int
	Pinned    bool
	Preview   string
	Stamp     int64
}

// QuoteSelf identifies the linked account even after a device change.
const QuoteSelf = "self"

type Message struct {
	QuoteID, QuoteJID, QuoteText, QuoteAuthor string
	JID, ID, Sender, SenderJID, Body          string
	Stamp                                     int64
	BodyRunes                                 int
	Outgoing                                  bool
	Receipt                                   ReceiptState
	Media                                     Media
	HasMedia                                  bool
	HasPreview                                bool
	HasEmbedded                               bool
}
type Execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s Store) Init(ctx context.Context) error {
	if _, err := s.DB.ExecContext(ctx, Schema+MediaSchema); err != nil {
		return err
	}
	var hasStickerSyncVersion bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('ui_sticker_catalog_sync') WHERE name='version')`).Scan(&hasStickerSyncVersion); err != nil {
		return err
	}
	if !hasStickerSyncVersion {
		if _, err := s.DB.ExecContext(ctx, `ALTER TABLE ui_sticker_catalog_sync ADD COLUMN version INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	var hasFavoritePosition bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('ui_favorite_stickers') WHERE name='position')`).Scan(&hasFavoritePosition); err != nil {
		return err
	}
	if !hasFavoritePosition {
		if _, err := s.DB.ExecContext(ctx, `ALTER TABLE ui_favorite_stickers ADD COLUMN position INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	var hasFavoriteActionStamp bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('ui_favorite_stickers') WHERE name='action_stamp')`).Scan(&hasFavoriteActionStamp); err != nil {
		return err
	}
	if !hasFavoriteActionStamp {
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `ALTER TABLE ui_favorite_stickers ADD COLUMN action_stamp INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ui_favorite_stickers
SET action_stamp=CASE WHEN position BETWEEN -99999999999 AND -1 THEN -position*1000 ELSE max(-position,0) END,
 position=0`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ui_recent_stickers SET stamp=stamp*1000 WHERE stamp>0 AND stamp<100000000000`); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	if _, err := s.DB.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS ui_favorite_sticker_order ON ui_favorite_stickers(
account,(position=0 AND action_stamp>0) DESC,(CASE WHEN position=0 THEN action_stamp ELSE 0 END) DESC,
(position=0),position) WHERE descriptor IS NOT NULL`); err != nil {
		return err
	}
	for _, column := range []string{"sender_jid", "quote_id", "quote_jid", "quote_text"} {
		var exists bool
		if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('ui_messages') WHERE name=?)`, column).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err := s.DB.ExecContext(ctx, `ALTER TABLE ui_messages ADD COLUMN `+column+` TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s Store) Name(ctx context.Context, q Execer, jid, name string, rank int) error {
	if jid == "" {
		return nil
	}
	var err error
	jid, err = Canonical(ctx, q, jid)
	if err != nil {
		return err
	}
	name = Limit(name, 120)
	if name == "" {
		rank = 0
	}
	_, err = q.ExecContext(ctx, `INSERT INTO ui_chats(account,jid,name,rank) VALUES(?,?,?,?) ON CONFLICT(account,jid) DO UPDATE SET name=excluded.name,rank=excluded.rank WHERE excluded.rank>=ui_chats.rank AND excluded.name<>'' AND (excluded.name<>ui_chats.name OR excluded.rank<>ui_chats.rank)`, s.Account, jid, name, rank)
	return err
}
func (s Store) Save(ctx context.Context, q Execer, m Message, live bool) error {
	_, err := s.SaveNew(ctx, q, m, live)
	return err
}

func (s Store) SaveNew(ctx context.Context, q Execer, m Message, live bool) (bool, error) {
	if m.JID == "" || m.ID == "" || m.Body == "" {
		return false, nil
	}
	var err error
	m.JID, err = Canonical(ctx, q, m.JID)
	if err != nil {
		return false, err
	}
	if err := s.Name(ctx, q, m.JID, "", 0); err != nil {
		return false, err
	}
	inserted, err := s.InsertMessage(ctx, q, m)
	if err != nil || !inserted {
		return false, err
	}
	unread := 0
	if live && !m.Outgoing {
		unread = 1
	}
	return true, s.UpdateChat(ctx, q, m.JID, m.Stamp, unread)
}

// InsertMessage writes to an existing, canonical conversation. History
// imports can reuse that conversation for the entire transaction.
func (s Store) InsertMessage(ctx context.Context, q Execer, m Message) (bool, error) {
	if m.JID == "" || m.ID == "" || m.Body == "" {
		return false, nil
	}
	body := strings.ReplaceAll(strings.ToValidUTF8(m.Body, "?"), "\x00", " ")
	result, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO ui_messages(account,jid,id,sender,sender_jid,body,stamp,outgoing,quote_id,quote_jid,quote_text) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, s.Account, m.JID, m.ID, Limit(m.Sender, 120), m.SenderJID, body, m.Stamp, m.Outgoing, m.QuoteID, m.QuoteJID, m.QuoteText)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 && m.SenderJID != "" {
		// History can restore the participant ID on messages saved by older builds.
		_, err = q.ExecContext(ctx, `UPDATE ui_messages SET sender_jid=? WHERE account=? AND jid=? AND id=? AND sender_jid=''`, m.SenderJID, s.Account, m.JID, m.ID)
	}
	if err == nil && n == 0 && m.QuoteText != "" {
		_, err = q.ExecContext(ctx, `UPDATE ui_messages SET quote_id=?,quote_jid=?,quote_text=? WHERE account=? AND jid=? AND id=? AND quote_text=''`, m.QuoteID, m.QuoteJID, m.QuoteText, s.Account, m.JID, m.ID)
	}
	if err == nil && n == 0 && len(body) > 4096 {
		// A fresh history copy can restore a message cut by the old storage limit.
		_, err = q.ExecContext(ctx, `UPDATE ui_messages SET body=? WHERE account=? AND jid=? AND id=? AND body=?`, body, s.Account, m.JID, m.ID, Limit(body, 4096))
	}
	return n > 0, err
}

func (s Store) UpdateChat(ctx context.Context, q Execer, jid string, stamp int64, unread int) error {
	_, err := q.ExecContext(ctx, `UPDATE ui_chats SET updated=max(updated,?1),
unread=unread+CASE WHEN NOT EXISTS(
SELECT 1 FROM ui_read_state WHERE account=?3 AND jid=?4 AND read_through>0 AND read_through>=?1
) THEN ?2 ELSE 0 END
WHERE account=?3 AND jid=?4 AND (updated<?1 OR ?2>0)`, stamp, unread, s.Account, jid)
	return err
}

const (
	FilterAll = iota
	FilterUnread
	FilterGroups
	FilterArchived
)

const archivedChats = `archived(jid) AS (
 SELECT chat_jid FROM whatsmeow_chat_settings WHERE our_jid=?1 AND archived
 UNION SELECT l.pn||'@s.whatsapp.net' FROM whatsmeow_chat_settings s
 JOIN whatsmeow_lid_map l ON s.chat_jid LIKE '%@lid' AND l.lid=substr(s.chat_jid,1,instr(s.chat_jid,'@')-1)
 WHERE s.our_jid=?1 AND s.archived
)`

// matches. Resolve contact names, overrides and message previews for those
// candidates, including phone-number aliases of pinned LIDs.
const chatCandidates = `WITH ` + archivedChats + `, recent AS (
 SELECT jid FROM ui_chats WHERE account=?1 AND updated>0
 AND (?2=0 OR (?3=1 AND unread>0) OR (?4=2 AND jid LIKE '%@g.us') OR ?2=3)
 AND (jid IN (SELECT jid FROM archived))=(?2=3)
 ORDER BY updated DESC,jid LIMIT (?7+?5)
), pin_sources(jid) AS (
 SELECT jid FROM ui_history_pins WHERE account=?1 AND pin>0
 UNION ALL SELECT jid FROM ui_pin_overrides WHERE account=?1 AND pinned
 UNION ALL SELECT chat_jid FROM whatsmeow_chat_settings WHERE our_jid=?1 AND pinned
), candidates(jid) AS (
 SELECT jid FROM recent UNION SELECT jid FROM pin_sources
 UNION SELECT l.pn||'@s.whatsapp.net' FROM pin_sources p
 JOIN whatsmeow_lid_map l ON p.jid LIKE '%@lid' AND l.lid=substr(p.jid,1,instr(p.jid,'@')-1)
) `

func (s Store) Chats(ctx context.Context, offset, filter int, search string) ([]Chat, error) {
	return s.ChatPage(ctx, offset, ViewRows, filter, search)
}

func (s Store) ChatPage(ctx context.Context, offset, limit, filter int, search string) ([]Chat, error) {
	query := `SELECT c.jid,COALESCE(NULLIF(p.full_name,''),NULLIF(a.full_name,''),NULLIF(p.first_name,''),NULLIF(a.first_name,''),CASE WHEN c.rank>=4 THEN NULLIF(c.name,'') END,NULLIF(p.push_name,''),NULLIF(a.push_name,''),NULLIF(p.business_name,''),NULLIF(a.business_name,''),NULLIF(c.name,''),'') AS display_name,c.unread,COALESCE((SELECT substr(m.body,1,120) FROM ui_messages m WHERE m.account=c.account AND m.jid=c.jid ORDER BY m.stamp DESC,m.id DESC LIMIT 1),''),c.updated,COALESCE(o.pinned, COALESCE(pa.pinned,0) OR COALESCE(pp.pinned,0) OR max(COALESCE(h.pin,0),COALESCE(ha.pin,0))>0) AS is_pinned FROM ui_chats c
LEFT JOIN whatsmeow_lid_map l ON l.pn=substr(c.jid,1,instr(c.jid,'@')-1) AND c.jid LIKE '%@s.whatsapp.net'
LEFT JOIN whatsmeow_contacts p ON p.our_jid=c.account AND p.their_jid=c.jid
LEFT JOIN whatsmeow_contacts a ON a.our_jid=c.account AND a.their_jid=l.lid||'@lid'
LEFT JOIN whatsmeow_chat_settings pp ON pp.our_jid=c.account AND pp.chat_jid=c.jid
LEFT JOIN whatsmeow_chat_settings pa ON pa.our_jid=c.account AND pa.chat_jid=l.lid||'@lid'
LEFT JOIN ui_history_pins h ON h.account=c.account AND h.jid=c.jid
LEFT JOIN ui_history_pins ha ON ha.account=c.account AND ha.jid=l.lid||'@lid'
LEFT JOIN ui_pin_overrides o ON o.account=c.account AND o.jid=(
 SELECT pin.jid FROM ui_pin_overrides pin WHERE pin.account=c.account
 AND pin.jid IN (c.jid,l.lid||'@lid') ORDER BY pin.stamp DESC, pin.pinned ASC, pin.jid DESC LIMIT 1
)
WHERE c.account=?1 AND (c.jid NOT LIKE '%@lid' OR NOT EXISTS (
 SELECT 1 FROM whatsmeow_lid_map lm JOIN ui_chats pn ON pn.account=c.account AND pn.jid=lm.pn||'@s.whatsapp.net'
 WHERE lm.lid=substr(c.jid,1,instr(c.jid,'@')-1) AND lm.pn<>'' AND pn.updated>0))
 AND (c.updated>0 OR is_pinned) AND (?2=0 OR (?3=1 AND c.unread>0) OR (?4=2 AND c.jid LIKE '%@g.us') OR ?2=3) AND (c.jid IN (SELECT jid FROM archived))=(?2=3) ORDER BY is_pinned DESC,CASE WHEN is_pinned THEN max(COALESCE(o.stamp,0),COALESCE(h.pin,0),COALESCE(ha.pin,0)) ELSE 0 END DESC,c.updated DESC,c.jid LIMIT ?7 OFFSET ?5`
	args := []any{s.Account, filter, filter, filter, offset, search, limit}
	if search == "" {
		query = chatCandidates + strings.Replace(query, "FROM ui_chats c",
			"FROM candidates k CROSS JOIN ui_chats c ON c.account=?1 AND c.jid=k.jid", 1)
	} else {
		query = strings.Replace(query, " AND (c.jid IN (SELECT jid FROM archived))=(?2=3)", "", 1)
		query = strings.Replace(query, " AND (c.updated>0 OR is_pinned)", "", 1)
		// Include synced address-book entries even when they have no message history.
		query = strings.Replace(query, "FROM ui_chats c", `FROM (
SELECT account,jid,name,rank,unread,updated FROM ui_chats WHERE account=?1
UNION ALL
SELECT DISTINCT cp.our_jid,COALESCE(lm.pn||'@s.whatsapp.net',cp.their_jid),'',0,0,0
FROM whatsmeow_contacts cp
LEFT JOIN whatsmeow_lid_map lm ON lm.lid=substr(cp.their_jid,1,instr(cp.their_jid,'@')-1) AND cp.their_jid LIKE '%@lid'
WHERE cp.our_jid=?1 AND instr(cp.their_jid,':')=0
AND NOT EXISTS (SELECT 1 FROM ui_chats existing WHERE existing.account=cp.our_jid
AND existing.jid=COALESCE(lm.pn||'@s.whatsapp.net',cp.their_jid))
) c`, 1)
		query = strings.Replace(query, " ORDER BY is_pinned", ` AND (instr(lower(display_name),lower(?6))>0 OR (c.jid LIKE '%@s.whatsapp.net' AND instr(substr(c.jid,1,instr(c.jid,'@')-1),ltrim(?6,'+'))>0 AND ltrim(?6,'+')<>'')) ORDER BY is_pinned`, 1)
	}
	return s.chatRows(ctx, query, args...)
}

func (s Store) chatRows(ctx context.Context, query string, args ...any) ([]Chat, error) {
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Chat
	for rows.Next() {
		var c Chat
		if err = rows.Scan(&c.JID, &c.Name, &c.Unread, &c.Preview, &c.Stamp, &c.Pinned); err != nil {
			return nil, err
		}
		if c.Name == "" {
			c.Name = fallbackName(c.JID)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

const senderName = `COALESCE(NULLIF(c.full_name,''),NULLIF(a.full_name,''),NULLIF(c.first_name,''),NULLIF(a.first_name,''),
NULLIF(n.name,''),NULLIF(an.name,''),NULLIF(c.push_name,''),NULLIF(a.push_name,''),NULLIF(m.sender,''))`
const senderJoins = `
LEFT JOIN whatsmeow_lid_map lp ON m.sender_jid=lp.lid||'@lid' AND lp.lid=substr(m.sender_jid,1,instr(m.sender_jid,'@')-1)
LEFT JOIN whatsmeow_lid_map pl ON m.sender_jid=pl.pn||'@s.whatsapp.net' AND pl.pn=substr(m.sender_jid,1,instr(m.sender_jid,'@')-1)
LEFT JOIN whatsmeow_contacts c ON c.our_jid=m.account AND c.their_jid=m.sender_jid
LEFT JOIN whatsmeow_contacts a ON a.our_jid=m.account AND a.their_jid=COALESCE(lp.pn||'@s.whatsapp.net',pl.lid||'@lid')
LEFT JOIN ui_chats n ON n.account=m.account AND n.jid=m.sender_jid AND n.rank>=4
LEFT JOIN ui_chats an ON an.account=m.account AND an.jid=COALESCE(lp.pn||'@s.whatsapp.net',pl.lid||'@lid') AND an.rank>=4`

func (s Store) Messages(ctx context.Context, jid string, offset int) ([]Message, error) {
	query := `SELECT m.id,m.sender,m.quote_id,m.quote_jid,m.quote_text,substr(m.body,1,?4),length(m.body),m.stamp,m.outgoing,COALESCE(r.state,0),COALESCE(p.kind,0),p.preview IS NOT NULL,COALESCE(p.checked,0),COALESCE(length(p.embedded),0)>0
FROM ui_messages m LEFT JOIN ui_receipts r ON (r.account,r.jid,r.id)=(m.account,m.jid,m.id)
LEFT JOIN ui_media p ON (p.account,p.jid,p.id)=(m.account,m.jid,m.id)`
	if strings.HasSuffix(jid, "@g.us") {
		query = strings.Replace(query, "m.id,m.sender,", `m.id,
COALESCE(`+senderName+`,'Unknown sender'),`, 1)
		query += senderJoins
	}
	query += ` WHERE m.account=?1 AND m.jid=?2 ORDER BY m.stamp DESC,m.id DESC LIMIT 6 OFFSET ?3`
	rows, err := s.DB.QueryContext(ctx, query, s.Account, jid, offset, ViewBodyRunes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m := Message{JID: jid}
		if err = rows.Scan(&m.ID, &m.Sender, &m.QuoteID, &m.QuoteJID, &m.QuoteText, &m.Body, &m.BodyRunes, &m.Stamp, &m.Outgoing, &m.Receipt, &m.Media.Kind, &m.HasPreview, &m.Media.Checked, &m.HasEmbedded); err != nil {
			return nil, err
		}
		m.HasMedia = m.Media.Kind != 0
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The console shares one SQL connection. Finish reading the page before
	// looking up authors, and only do extra work for visible replies.
	for i := range out {
		m := &out[i]
		if m.QuoteText != "" {
			if err := s.quoteAuthor(ctx, m); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func (s Store) quoteAuthor(ctx context.Context, m *Message) error {
	if m.QuoteJID == QuoteSelf {
		return nil
	}
	// Prefer the original row when it is still in this conversation. Otherwise
	// the embedded participant can resolve through the same contacts as senders.
	query := `SELECT COALESCE(o.outgoing,0),COALESCE(NULLIF(n.name,''),NULLIF(o.sender,''),'')
 FROM (SELECT ?1 account,?2 jid) chat
 LEFT JOIN ui_messages o ON o.account=chat.account AND o.jid=chat.jid AND o.id=?3
 LEFT JOIN ui_chats n ON n.account=chat.account AND n.jid=chat.jid`
	if strings.HasSuffix(m.JID, "@g.us") {
		query = `WITH m AS (SELECT ?1 account,COALESCE(NULLIF(o.sender_jid,''),?4) sender_jid,o.sender,o.outgoing
 FROM (SELECT 1) LEFT JOIN ui_messages o ON o.account=?1 AND o.jid=?2 AND o.id=?3)
 SELECT COALESCE(m.outgoing,0),COALESCE(` + senderName + `,'') FROM m` + senderJoins
	}
	var mine bool
	args := []any{s.Account, m.JID, m.QuoteID}
	if strings.HasSuffix(m.JID, "@g.us") {
		args = append(args, m.QuoteJID)
	}
	if err := s.DB.QueryRowContext(ctx, query, args...).Scan(&mine, &m.QuoteAuthor); err != nil {
		return err
	}
	if mine {
		m.QuoteJID = QuoteSelf
		m.QuoteAuthor = ""
	} else if m.QuoteAuthor == "" && strings.HasSuffix(m.QuoteJID, "@s.whatsapp.net") {
		m.QuoteAuthor = "+" + strings.TrimSuffix(m.QuoteJID, "@s.whatsapp.net")
	}
	return nil
}

// MessageText loads a bounded UTF-8 window of the message currently on screen.
func (s Store) MessageText(ctx context.Context, m Message, part int) (string, error) {
	if part == 0 {
		return m.Body, nil
	}
	var body string
	err := s.DB.QueryRowContext(ctx, `SELECT substr(body,?,?) FROM ui_messages WHERE account=? AND jid=? AND id=?`,
		part*ViewBodyRunes+1, ViewBodyRunes, s.Account, m.JID, m.ID).Scan(&body)
	return body, err
}
func (s Store) Avatar(ctx context.Context, jid string) ([]byte, int64, error) {
	var b []byte
	var checked int64
	err := s.DB.QueryRowContext(ctx, `SELECT avatar,avatar_checked FROM ui_chats WHERE account=? AND jid=?`, s.Account, jid).Scan(&b, &checked)
	return b, checked, err
}
func (s Store) SetAvatar(ctx context.Context, jid string, b []byte, checked int64) error {
	jid, err := Canonical(ctx, s.DB, jid)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `UPDATE ui_chats SET avatar=?,avatar_checked=? WHERE account=? AND jid=?`, b, checked, s.Account, jid)
	return err
}
func Limit(s string, n int) string {
	if len(s) <= n {
		return strings.ToValidUTF8(s, "?")
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.ToValidUTF8(s[:n], "?")
}

// ConsoleText prevents remote messages from injecting terminal control sequences.
func ConsoleText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		if r > 126 {
			return '?'
		}
		return r
	}, s)
}

func (s Store) ClockZone(ctx context.Context) (int, error) {
	var zone int
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE((SELECT zone FROM ui_clock WHERE id=1),0)`).Scan(&zone)
	return zone, err
}

func (s Store) SaveClockZone(ctx context.Context, zone int) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO ui_clock(id,zone) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET zone=excluded.zone`, zone)
	return err
}

// OldestMessage anchors the next page requested from the primary phone.
func (s Store) OldestMessage(ctx context.Context, jid string) (Message, error) {
	m := Message{JID: jid}
	err := s.DB.QueryRowContext(ctx, `SELECT id,stamp,outgoing FROM ui_messages
WHERE account=? AND jid=? ORDER BY stamp ASC,id ASC LIMIT 1`, s.Account, jid).Scan(&m.ID, &m.Stamp, &m.Outgoing)
	return m, err
}
