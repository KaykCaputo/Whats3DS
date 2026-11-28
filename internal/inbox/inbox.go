// Package inbox persists the local, account-scoped messaging view.
package inbox

import (
	"context"
	"database/sql"
	"strings"
	"unicode"
	"unicode/utf8"
)

const Schema = `CREATE TABLE IF NOT EXISTS ui_chats (account TEXT NOT NULL, jid TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', rank INTEGER NOT NULL DEFAULT 0, updated INTEGER NOT NULL DEFAULT 0, unread INTEGER NOT NULL DEFAULT 0, avatar BLOB, avatar_checked INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(account,jid));
CREATE TABLE IF NOT EXISTS ui_messages (account TEXT NOT NULL, jid TEXT NOT NULL, id TEXT NOT NULL, sender TEXT NOT NULL, body TEXT NOT NULL, stamp INTEGER NOT NULL, outgoing INTEGER NOT NULL, PRIMARY KEY(account,jid,id));
CREATE INDEX IF NOT EXISTS ui_messages_order ON ui_messages(account,jid,stamp DESC,id DESC);
CREATE TABLE IF NOT EXISTS ui_history_pins (account TEXT NOT NULL, jid TEXT NOT NULL, pin INTEGER NOT NULL, PRIMARY KEY(account,jid));
CREATE INDEX IF NOT EXISTS ui_chats_order ON ui_chats(account,updated DESC,jid);`

type Store struct {
	DB      *sql.DB
	Account string
}
type Chat struct {
	JID, Name string
	Unread    int
	Pinned    bool
	Preview   string
	Stamp     int64
}
type Message struct {
	JID, ID, Sender, Body string
	Stamp                 int64
	Outgoing              bool
}
type Execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s Store) Init(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, Schema+MediaSchema)
	return err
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
	if m.JID == "" || m.ID == "" || m.Body == "" {
		return nil
	}
	var err error
	m.JID, err = Canonical(ctx, q, m.JID)
	if err != nil {
		return err
	}
	if err := s.Name(ctx, q, m.JID, "", 0); err != nil {
		return err
	}
	result, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO ui_messages(account,jid,id,sender,body,stamp,outgoing) VALUES(?,?,?,?,?,?,?)`, s.Account, m.JID, m.ID, Limit(m.Sender, 120), Limit(m.Body, 4096), m.Stamp, m.Outgoing)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	unread := 0
	if live && !m.Outgoing {
		unread = 1
	}
	_, err = q.ExecContext(ctx, `UPDATE ui_chats SET updated=max(updated,?),unread=unread+? WHERE account=? AND jid=?`, m.Stamp, unread, s.Account, m.JID)
	return err
}
func (s Store) Chats(ctx context.Context, offset, filter int) ([]Chat, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT c.jid,COALESCE(NULLIF(p.full_name,''),NULLIF(a.full_name,''),CASE WHEN c.rank>=4 THEN NULLIF(c.name,'') END,NULLIF(p.first_name,''),NULLIF(a.first_name,''),NULLIF(p.business_name,''),NULLIF(a.business_name,''),CASE WHEN c.rank>=3 THEN NULLIF(c.name,'') END,NULLIF(p.push_name,''),NULLIF(a.push_name,''),NULLIF(c.name,''),''),c.unread,COALESCE((SELECT m.body FROM ui_messages m WHERE m.account=c.account AND m.jid=c.jid ORDER BY m.stamp DESC,m.id DESC LIMIT 1),''),c.updated,COALESCE(pa.pinned,pp.pinned,h.pin>0,0) AS is_pinned FROM ui_chats c
LEFT JOIN whatsmeow_lid_map l ON l.pn=substr(c.jid,1,instr(c.jid,'@')-1) AND c.jid LIKE '%@s.whatsapp.net'
LEFT JOIN whatsmeow_contacts p ON p.our_jid=c.account AND p.their_jid=c.jid
LEFT JOIN whatsmeow_contacts a ON a.our_jid=c.account AND a.their_jid=l.lid||'@lid'
LEFT JOIN whatsmeow_chat_settings pp ON pp.our_jid=c.account AND pp.chat_jid=c.jid
LEFT JOIN whatsmeow_chat_settings pa ON pa.our_jid=c.account AND pa.chat_jid=l.lid||'@lid'
LEFT JOIN ui_history_pins h ON h.account=c.account AND h.jid=c.jid
WHERE c.account=? AND (?=0 OR (?=1 AND c.unread>0) OR (?=2 AND c.jid LIKE '%@g.us')) ORDER BY is_pinned DESC,CASE WHEN is_pinned THEN COALESCE(h.pin,0) ELSE 0 END DESC,c.updated DESC,c.jid LIMIT 3 OFFSET ?`, s.Account, filter, filter, filter, offset)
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
			c.Name = c.JID
			if strings.HasSuffix(c.JID, "@s.whatsapp.net") {
				c.Name = "+" + strings.TrimSuffix(c.JID, "@s.whatsapp.net")
			} else if strings.HasSuffix(c.JID, "@lid") {
				c.Name = "Unknown contact"
			}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
func (s Store) Messages(ctx context.Context, jid string, offset int) ([]Message, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,sender,body,stamp,outgoing FROM ui_messages WHERE account=? AND jid=? ORDER BY stamp DESC,id DESC LIMIT 6 OFFSET ?`, s.Account, jid, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m := Message{JID: jid}
		if err = rows.Scan(&m.ID, &m.Sender, &m.Body, &m.Stamp, &m.Outgoing); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
func (s Store) Read(ctx context.Context, jid string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE ui_chats SET unread=0 WHERE account=? AND jid=?`, s.Account, jid)
	return err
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
