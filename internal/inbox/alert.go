package inbox

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

const (
	UnnamedGroup   = "Unnamed group"
	UnknownContact = "Unknown contact"
)

// fallbackName never shows the internal address of a chat.
func fallbackName(jid string) string {
	switch {
	case strings.HasSuffix(jid, "@g.us"):
		return UnnamedGroup
	case strings.HasSuffix(jid, "@s.whatsapp.net"):
		return "+" + strings.TrimSuffix(jid, "@s.whatsapp.net")
	default:
		return UnknownContact
	}
}

func (s Store) UnnamedGroups(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT jid FROM ui_chats
WHERE account=? AND rank<4 AND jid LIKE '%@g.us' ORDER BY updated DESC,jid LIMIT 200`, s.Account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var groups []string
	for rows.Next() {
		var jid string
		if err := rows.Scan(&jid); err != nil {
			return nil, err
		}
		groups = append(groups, jid)
	}
	return groups, rows.Err()
}

func (s Store) Alert(ctx context.Context, jid string, now int64) (string, int, error) {
	jid, err := Canonical(ctx, s.DB, jid)
	if err != nil {
		return "", 0, err
	}
	var name string
	var quiet bool
	var count int
	err = s.DB.QueryRowContext(ctx, `SELECT c.unread,COALESCE(NULLIF(p.full_name,''),NULLIF(a.full_name,''),NULLIF(p.first_name,''),NULLIF(a.first_name,''),
CASE WHEN c.rank>=4 THEN NULLIF(c.name,'') END,NULLIF(p.push_name,''),NULLIF(a.push_name,''),NULLIF(p.business_name,''),NULLIF(a.business_name,''),NULLIF(c.name,''),''),
EXISTS(SELECT 1 FROM whatsmeow_chat_settings q WHERE q.our_jid=c.account AND q.chat_jid IN (c.jid,l.lid||'@lid')
 AND (q.archived OR q.muted_until<0 OR q.muted_until>?3))
FROM ui_chats c
LEFT JOIN whatsmeow_lid_map l ON l.pn=substr(c.jid,1,instr(c.jid,'@')-1) AND c.jid LIKE '%@s.whatsapp.net'
LEFT JOIN whatsmeow_contacts p ON p.our_jid=c.account AND p.their_jid=c.jid
LEFT JOIN whatsmeow_contacts a ON a.our_jid=c.account AND a.their_jid=l.lid||'@lid'
WHERE c.account=?1 AND c.jid=?2`, s.Account, jid, now).Scan(&count, &name, &quiet)
	if errors.Is(err, sql.ErrNoRows) || quiet {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	if name == "" {
		name = fallbackName(jid)
	}
	return name, count, nil
}
