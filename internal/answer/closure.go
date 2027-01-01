package answer

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Another program can keep a table of which of its codes is under which, to search its records fast. It
// sends each new code here once, and gets the new lines for its table. A missing line means "no" there, so
// all codes must be from complete code systems, and comparing them must always give an answer.

const (
	// MaxClosure is the most codes in one request.
	MaxClosure = 1000
	// MaxCodes is the most codes in one table. It is not more than maxLines, so that a code that all
	// others are under can still be added.
	MaxCodes = 200_000
	// MaxClosures is the most tables.
	MaxClosures = 1000
	// maxLines is the most lines in one answer.
	maxLines = 200_000
)

// Coding is a code that someone sends.
type Coding struct{ System, Version, Code string }

// Closure is an answer: the lines that are new since a version of the table.
type Closure struct {
	Version int
	Groups  []ClosureGroup
}

// ClosureGroup has the lines of one code system.
type ClosureGroup struct {
	System, Version string
	Lines           []ClosureLine
}

// ClosureLine says that Low is under High.
type ClosureLine struct{ Low, High string }

func again(text string) error { return &Problem{422, "conflict", text, ""} }

func closureName(name string) error {
	if name == "" || utf8.RuneCountInString(name) > 200 || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return invalid("the name of the closure table is empty or not valid")
	}
	return nil
}

// StartClosure makes an empty table, also if there is one with this name.
func (t *Tx) StartClosure(name string) error {
	if err := closureName(name); err != nil {
		return err
	}
	var tables int
	if err := t.tx.QueryRow(t.ctx, "SELECT count(*) FROM closure WHERE name <> $1", name).Scan(&tables); err != nil {
		return err
	}
	if tables >= MaxClosures {
		return &Problem{422, "too-costly", "there are too many closure tables; the administrator can remove those that nobody uses", ""}
	}
	// This row is locked from here on, so nobody can add a code in between.
	if _, err := t.tx.Exec(t.ctx, "INSERT INTO closure (name) VALUES ($1) ON CONFLICT (name) DO UPDATE SET version = 0, codes = 0, changed = now()", name); err != nil {
		return err
	}
	for _, table := range []string{"closure_code", "closure_system"} {
		if _, err := t.tx.Exec(t.ctx, "DELETE FROM "+table+" WHERE closure = $1", name); err != nil {
			return err
		}
	}
	return nil
}

// EndClosure forgets a table.
func (t *Tx) EndClosure(name string) error {
	if err := closureName(name); err != nil {
		return err
	}
	_, err := t.tx.Exec(t.ctx, "DELETE FROM closure WHERE name = $1", name)
	return err
}

// openClosure finds a table and keeps others from changing it until this is done. It returns the version
// of each code system in it.
func (t *Tx) openClosure(name string) (version int, systems map[string]Version, err error) {
	if err := closureName(name); err != nil {
		return 0, nil, err
	}
	err = t.tx.QueryRow(t.ctx, "SELECT version FROM closure WHERE name = $1 FOR UPDATE", name).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, missing("there is no closure table with this name; start one with only the name")
	}
	if err != nil {
		return 0, nil, err
	}
	rows, err := t.tx.Query(t.ctx, "SELECT url, named, version_id FROM closure_system WHERE closure = $1 ORDER BY url", name)
	if err != nil {
		return 0, nil, err
	}
	type system struct {
		URL, Named string
		ID         int32
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[system])
	if err != nil {
		return 0, nil, err
	}
	systems = map[string]Version{}
	for _, s := range list {
		v, err := t.resolve(s.URL, s.Named)
		var p *Problem
		if err != nil && !errors.As(err, &p) {
			return 0, nil, err
		}
		if err != nil || v.ID != s.ID {
			return 0, nil, again("another version of a code system answers now than when the closure table was started; start the table again and send all codes")
		}
		systems[s.URL] = v
	}
	return version, systems, nil
}

// AddToClosure adds codes, all or none, and returns the lines that are new.
func (t *Tx) AddToClosure(name string, codes []Coding) (Closure, error) {
	if len(codes) > MaxClosure {
		return Closure{}, &Problem{422, "too-costly", fmt.Sprintf("at most %d codes can be added at once; send the others after these", MaxClosure), ""}
	}
	before, systems, err := t.openClosure(name)
	if err != nil {
		return Closure{}, err
	}
	type named struct{ url, version string }
	groups := map[named][]string{}
	var order []named
	for _, c := range codes {
		of := named{c.System, c.Version}
		if groups[of] == nil {
			order = append(order, of)
		}
		groups[of] = append(groups[of], c.Code)
	}
	add := map[int32][]int32{} // the codes of each version
	for _, of := range order {
		v, err := t.forClosure(name, of.url, of.version, systems)
		if err != nil {
			return Closure{}, err
		}
		ids, err := t.forTable(v, of.version != "", groups[of])
		if err != nil {
			return Closure{}, err
		}
		add[v.ID] = append(add[v.ID], ids...)
	}
	var added int64
	for id, concepts := range add {
		tag, err := t.tx.Exec(t.ctx, "INSERT INTO closure_code (closure, version_id, concept, added) SELECT $1, $2, x, $3 FROM unnest($4::int[]) x ON CONFLICT DO NOTHING", name, id, before+1, concepts)
		if err != nil {
			return Closure{}, err
		}
		added += tag.RowsAffected()
	}
	if added == 0 {
		return Closure{Version: before}, nil
	}
	var size int
	if err := t.tx.QueryRow(t.ctx, "UPDATE closure SET version = $2, codes = codes + $3, changed = now() WHERE name = $1 RETURNING codes", name, before+1, added).Scan(&size); err != nil {
		return Closure{}, err
	}
	if size > MaxCodes {
		return Closure{}, &Problem{422, "too-costly", fmt.Sprintf("a closure table can have at most %d codes", MaxCodes), ""}
	}
	return t.lines(name, before+1, before, systems)
}

// forTable finds codes for a table.
func (t *Tx) forTable(v Version, named bool, codes []string) ([]int32, error) {
	// Nearly all are found at once. lookup knows what to say about the others.
	there := map[string]int32{}
	clean := slices.DeleteFunc(slices.Clone(codes), func(c string) bool { return strings.IndexByte(c, 0) >= 0 })
	rows, err := t.tx.Query(t.ctx, fmt.Sprintf("SELECT code, id FROM concept_l%d WHERE version_id = $1 AND code = ANY($2) AND NOT place", v.LoadID), v.ID, clean)
	if err != nil {
		return nil, err
	}
	var code string
	var id int32
	if _, err := pgx.ForEachRow(rows, []any{&code, &id}, func() error { there[code] = id; return nil }); err != nil {
		return nil, err
	}
	var ids []int32
	for _, c := range codes {
		if id, ok := there[c]; ok {
			ids = append(ids, id)
			continue
		}
		found, err := t.lookup(v, named, c)
		switch {
		case err != nil:
			return nil, err
		case found == nil:
			return nil, &Problem{422, "code-invalid", "one of the codes does not exist in its code system, so none was added", NoCode}
		case found.made != nil:
			return nil, unsupported("one of the codes is made of several codes, and nobody can say for certain what it is not under, so none was added")
		}
		return nil, invalid("one of the codes is written in another way than in its code system, and would not be found in the table, so none was added")
	}
	return ids, nil
}

// forClosure returns the version that answers for a code system, and adds it to the table.
func (t *Tx) forClosure(name, url, version string, systems map[string]Version) (Version, error) {
	if url == "" {
		return Version{}, invalid("name the code system of each code")
	}
	v, err := t.resolve(url, version)
	var p *Problem
	if errors.As(err, &p) && p.Status == 404 { // here, 404 means that there is no such table
		err = &Problem{422, "incomplete", p.Text, p.Kind}
	}
	if err != nil {
		return Version{}, err
	}
	have, ok := systems[url]
	switch {
	case ok && have.ID != v.ID:
		return Version{}, again("the closure table has codes of another version of this code system, and the versions may not agree")
	case ok:
		return v, nil
	case v.Hierarchy != "is-a":
		return Version{}, unsupported("the files of this code system don't say which code is under which")
	case v.Content != "complete":
		return Version{}, notKnown("not all codes of this code system are loaded, so nobody can say that one is not under another")
	}
	systems[url] = v
	_, err = t.tx.Exec(t.ctx, "INSERT INTO closure_system (closure, url, named, version_id) VALUES ($1, $2, $3, $4)", name, url, version, v.ID)
	return v, err
}

// ReplayClosure returns all lines that are new since a version of the table.
func (t *Tx) ReplayClosure(name, since string) (Closure, error) {
	now, systems, err := t.openClosure(name)
	if err != nil {
		return Closure{}, err
	}
	from, err := strconv.ParseUint(since, 10, 31)
	if err != nil {
		return Closure{}, invalid("the version is not one of a closure table")
	}
	if int(from) > now {
		return Closure{}, again("the closure table never had this version, so it was started again; send all codes again")
	}
	return t.lines(name, now, int(from), systems)
}

// lines finds the lines that are new since a version: either the lower or the higher code is.
func (t *Tx) lines(name string, now, since int, systems map[string]Version) (Closure, error) {
	all, count := Closure{Version: now}, 0
	for _, url := range slices.Sorted(maps.Keys(systems)) {
		v := systems[url]
		var fresh, old []int32
		if err := t.tx.QueryRow(t.ctx, `SELECT array_agg(concept) FILTER (WHERE added > $3), array_agg(concept) FILTER (WHERE added <= $3)
			FROM closure_code WHERE closure = $1 AND version_id = $2`, name, v.ID, since).Scan(&fresh, &old); err != nil {
			return Closure{}, err
		}
		if fresh == nil {
			continue
		}
		// The codes go into the question, because the database doesn't know how many a table has, and
		// then chooses a slow way. With + 0 it can't use the index for that side.
		parts := [][2]any{{fresh, slices.Concat(fresh, old)}}
		ways := []string{"concept = ANY($1) AND ancestor + 0 = ANY($2)"}
		if old != nil {
			parts = append(parts, [2]any{old, fresh})
			ways = append(ways, "concept + 0 = ANY($1) AND ancestor = ANY($2)")
		}
		var pairs [][2]int32
		for i, way := range ways {
			rows, err := t.tx.Query(t.ctx, fmt.Sprintf("SELECT concept, ancestor FROM above_l%d WHERE %s AND concept <> ancestor LIMIT %d", v.LoadID, way, maxLines+1-count), parts[i][0], parts[i][1])
			if err != nil {
				return Closure{}, err
			}
			var p [2]int32
			tag, err := pgx.ForEachRow(rows, []any{&p[0], &p[1]}, func() error { pairs = append(pairs, p); return nil })
			if err != nil {
				return Closure{}, err
			}
			if count += int(tag.RowsAffected()); count > maxLines {
				return Closure{}, &Problem{422, "too-costly", fmt.Sprintf("this has more than %d new lines; add fewer codes at once, or start the table again", maxLines), ""}
			}
		}
		if pairs == nil {
			continue
		}
		code := map[int32]string{}
		for _, p := range pairs {
			code[p[0]], code[p[1]] = "", ""
		}
		rows, err := t.tx.Query(t.ctx, fmt.Sprintf("SELECT id, code FROM concept_l%d WHERE id = ANY($1)", v.LoadID), slices.Collect(maps.Keys(code)))
		if err != nil {
			return Closure{}, err
		}
		var id int32
		var c string
		if _, err := pgx.ForEachRow(rows, []any{&id, &c}, func() error { code[id] = c; return nil }); err != nil {
			return Closure{}, err
		}
		g := ClosureGroup{v.URL, v.Version, make([]ClosureLine, len(pairs))}
		for i, p := range pairs {
			g.Lines[i] = ClosureLine{code[p[0]], code[p[1]]}
		}
		slices.SortFunc(g.Lines, func(a, b ClosureLine) int {
			return cmp.Or(strings.Compare(a.Low, b.Low), strings.Compare(a.High, b.High))
		})
		all.Groups = append(all.Groups, g)
	}
	return all, nil
}
