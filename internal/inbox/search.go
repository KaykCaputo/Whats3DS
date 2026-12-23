package inbox

import (
	"context"
	"strings"
)

// MessageMatch points to the first occurrence in a stored message.
type MessageMatch struct {
	ID, Sender, Excerpt string
	Stamp               int64
	Outgoing            bool
	Part                int
}

// SearchMessages scans the selected chat in display order. Only the matching
// snippets and one lookahead row cross the SQLite/WASM boundary.
func (s Store) SearchMessages(ctx context.Context, jid, query string, offset int) ([]MessageMatch, bool, error) {
	query = strings.TrimSpace(query)
	if jid == "" || query == "" {
		return nil, false, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id,substr(sender,1,64),stamp,outgoing,pos,
 substr(body,max(1,pos-10),100) FROM (
 SELECT id,sender,stamp,outgoing,body,instr(lower(body),lower(?3)) AS pos
 FROM ui_messages WHERE account=?1 AND jid=?2
 ) WHERE pos>0 ORDER BY stamp DESC,id DESC LIMIT ?4 OFFSET ?5`, s.Account, jid, query, ViewRows+1, max(offset, 0))
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var matches []MessageMatch
	for rows.Next() {
		if len(matches) == ViewRows {
			return matches, true, nil
		}
		var match MessageMatch
		var pos int
		if err := rows.Scan(&match.ID, &match.Sender, &match.Stamp, &match.Outgoing, &pos, &match.Excerpt); err != nil {
			return nil, false, err
		}
		match.Part = (pos - 1) / ViewBodyRunes
		match.Excerpt = strings.Join(strings.Fields(match.Excerpt), " ")
		if pos > 11 {
			match.Excerpt = "…" + match.Excerpt
		}
		matches = append(matches, match)
	}
	return matches, false, rows.Err()
}

// MessageOffset resolves the ID at tap time so new arrivals don't shift a hit
// to a different message. Match the stamp and ID ordering used by Messages.
func (s Store) MessageOffset(ctx context.Context, jid, id string) (int, error) {
	var offset int
	err := s.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM ui_messages newer
 WHERE newer.account=?1 AND newer.jid=?2 AND (newer.stamp,newer.id)>(m.stamp,m.id))
 FROM ui_messages m WHERE m.account=?1 AND m.jid=?2 AND m.id=?3`, s.Account, jid, id).Scan(&offset)
	return offset, err
}
