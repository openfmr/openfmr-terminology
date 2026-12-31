package answer

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TooSlow reports whether PostgreSQL or the caller gave up because it took too long.
func TooSlow(err error) bool {
	var e *pgconn.PgError
	return errors.As(err, &e) && e.Code == "57014" || errors.Is(err, context.DeadlineExceeded)
}

// Resource is a loaded ValueSet or ConceptMap.
type Resource struct {
	ID   string // "" if only its address defines it
	Body map[string]json.RawMessage
}

var resourceID = regexp.MustCompile(`^(\d{1,9})-([0-9a-f]{32})$`)

// Resources lists value sets or maps. Every condition may be empty. It returns up to count, and whether
// there are more.
func (t *Tx) Resources(kind, id, url, version string, offset, count int) ([]Resource, bool, error) {
	if kind == "ConceptMap" && strings.Contains(url, "?fhir_cm=") && id == "" && version == "" {
		list, err := t.maps(Translate{URL: url})
		var p *Problem
		if errors.As(err, &p) || err == nil && (list[0].Refused != "" || offset > 0) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		return []Resource{byAddress(kind, url)}, false, nil
	}
	if s, err := implicit(url); kind == "ValueSet" && s != nil && id == "" && version == "" {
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
		return []Resource{byAddress(kind, url)}, false, nil
	} else if kind == "ValueSet" && err != nil {
		return nil, false, nil
	}
	load, sum := 0, ""
	if id != "" {
		m := resourceID.FindStringSubmatch(id)
		if m == nil {
			return nil, false, nil
		}
		load, _ = strconv.Atoi(m[1])
		sum = m[2]
	}
	rows, err := t.tx.Query(t.ctx, `SELECT load_id::text||'-'||md5(url||'|'||version), body FROM resource
		WHERE type = $7 AND ($1 = 0 OR load_id = $1 AND md5(url||'|'||version) = $2)
			AND ($3 = '' OR md5(url) = md5($3) AND url = $3) AND ($4 = '' OR version = $4)
		ORDER BY url, version, load_id LIMIT $5 OFFSET $6`, load, sum, url, version, count+1, offset, kind)
	if err != nil {
		return nil, false, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Resource, error) {
		var v Resource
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

// byAddress describes a resource that only its address defines.
func byAddress(kind, url string) Resource {
	text := func(s string) json.RawMessage { b, _ := json.Marshal(s); return b }
	return Resource{Body: map[string]json.RawMessage{"resourceType": text(kind), "url": text(url), "status": text("active")}}
}
