package answer

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TooSlow reports whether PostgreSQL or the caller gave up because it took too long.
func TooSlow(err error) bool {
	var e *pgconn.PgError
	return errors.As(err, &e) && e.Code == "57014" || errors.Is(err, context.DeadlineExceeded)
}

// ValueSet is a loaded value set.
type ValueSet struct {
	ID   string // "" if only its address defines it
	Body map[string]json.RawMessage
}

var valueSetID = regexp.MustCompile(`^(\d{1,9})-([0-9a-f]{32})$`)

// ValueSets lists value sets. Every condition may be empty. It returns up to count, and whether there
// are more.
func (t *Tx) ValueSets(id, url, version string, offset, count int) ([]ValueSet, bool, error) {
	if s, err := implicit(url); s != nil && id == "" && version == "" {
		// Only if it can be worked out, because asking for it means wanting to use it.
		b := &builder{t: t}
		from, err := b.sources(s, "", nil)
		if err == nil {
			_, err = b.set(s, from[0].version, nil)
		}
		var p *Problem
		if errors.As(err, &p) || offset > 0 {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		address, _ := json.Marshal(url)
		return []ValueSet{{Body: map[string]json.RawMessage{"resourceType": json.RawMessage(`"ValueSet"`), "url": address, "status": json.RawMessage(`"active"`)}}}, false, nil
	} else if err != nil {
		return nil, false, nil
	}
	load, sum := 0, ""
	if id != "" {
		m := valueSetID.FindStringSubmatch(id)
		if m == nil {
			return nil, false, nil
		}
		load, _ = strconv.Atoi(m[1])
		sum = m[2]
	}
	rows, err := t.tx.Query(t.ctx, `SELECT load_id::text||'-'||md5(url||'|'||version), body FROM resource
		WHERE type = 'ValueSet' AND ($1 = 0 OR load_id = $1 AND md5(url||'|'||version) = $2)
			AND ($3 = '' OR md5(url) = md5($3) AND url = $3) AND ($4 = '' OR version = $4)
		ORDER BY url, version, load_id LIMIT $5 OFFSET $6`, load, sum, url, version, count+1, offset)
	if err != nil {
		return nil, false, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ValueSet, error) {
		var v ValueSet
		var body string
		if err := r.Scan(&v.ID, &body); err != nil {
			return v, err
		}
		return v, json.Unmarshal([]byte(body), &v.Body)
	})
	if err != nil {
		return nil, false, err
	}
	more := len(list) > count
	return list[:min(len(list), count)], more, nil
}
