// Package load puts code systems into the database. A load writes to tables that nobody sees yet, and
// one transaction at the end shows all of it. If it fails, is stopped or crashes, nothing has changed.
package load

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/openfmr/openfmr-terminology/internal/archive"
	"github.com/openfmr/openfmr-terminology/internal/database"
	"github.com/openfmr/openfmr-terminology/internal/graph"
	"github.com/openfmr/openfmr-terminology/internal/source"
	"github.com/openfmr/openfmr-terminology/internal/words"
)

// MaxConcepts is the most codes that one load may have.
var MaxConcepts = 10_000_000

// ErrStopped says that someone stopped the load.
var ErrStopped = errors.New("the load was stopped")

// tables are the ones with a partition for each load, with their columns and indexes.
var tables = []struct {
	name    string
	columns []string
	indexes []string
}{
	{"concept", []string{"load_id", "version_id", "id", "code", "display", "inactive", "abstract", "place"}, []string{"UNIQUE (version_id, code)", "(version_id, lower(code))", "UNIQUE (id)"}},
	{"name", []string{"load_id", "concept", "language", "kind", "value", "preferred", "acceptable"}, []string{"(concept)"}},
	{"property", []string{"load_id", "concept", "code", "kind", "value"}, []string{"(concept)"}},
	{"relation", []string{"load_id", "source", "type", "target", "value", "grp"}, []string{"(source)", "(target, type)"}},
	{"member", []string{"load_id", "refset", "concept"}, []string{"UNIQUE (refset, concept)", "(concept)"}},
	{"parent", []string{"load_id", "child", "parent"}, []string{"UNIQUE (child, parent)", "(parent)"}},
	{"above", []string{"load_id", "ancestor", "concept"}, []string{"UNIQUE (ancestor, concept)", "UNIQUE (concept, ancestor)"}},
	{"resource", []string{"load_id", "type", "url", "version", "body"}, []string{"(type, md5(url))"}},
	{"search", []string{"load_id", "concept", "length", "words"}, []string{"USING gin (words)", "(concept)"}},
	{"concept_map", []string{"load_id", "id", "url", "version", "source_set", "target_set", "refused", "groups"}, []string{"UNIQUE (id)", "(md5(url))"}},
	{"mapping", []string{"load_id", "map", "grp", "code", "target", "display", "equivalence", "comment", "depends", "products"}, []string{"(lower(code), map)", "(lower(target), map)"}},
}

const (
	tableConcept = iota
	tableName
	tableProperty
	tableRelation
	tableMember
	tableParent
	tableAbove
	tableResource
	tableSearch
	tableMap
	tableMapping
	tableCount
)

func partition(table string, load int32) string { return fmt.Sprintf("%s_l%d", table, load) }

// Progress is how far a load is. Total is 0 if it is not known.
type Progress struct {
	Load        int32
	Stage       string
	Done, Total int64
}

// Options describe a load.
type Options struct {
	Format, File string
	// ConfirmedBy is who confirmed the right to use these files.
	ConfirmedBy string
	Source      source.Options
	// Progress is called about twice a second, if it is not nil.
	Progress func(Progress)
}

// Result is what was loaded.
type Result struct {
	Load     int32
	Versions []Version
	Pairs    int
	Notes    []string
}

// Version is one version that was loaded.
type Version struct {
	URL, Version string
	Concepts     int
}

type version struct {
	source.System
	id       int32
	concepts int
	has      map[string]bool // the properties
	rules    *source.Rules
}

type loader struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	db     *pgxpool.Pool
	id     int32
	format string

	versions []version
	codes    map[string]int32 // of the current version
	names    []string         // the code of each number, to report circles
	displays []uint64         // a hash of the display of each number
	edges    []graph.Edge
	members  map[[2]int32]struct{}
	notes    []string
	maps     int

	batches [tableCount][][]any
	queues  [tableCount]chan [][]any
	writers sync.WaitGroup

	mu    sync.Mutex
	stage string
	done  atomic.Int64
	total atomic.Int64
}

// Run loads a release. It returns after everyone can use it, or with an error and nothing changed.
func Run(ctx context.Context, db *pgxpool.Pool, set *archive.Set, o Options) (Result, error) {
	read, ok := source.Formats[o.Format]
	if !ok {
		return Result{}, fmt.Errorf("the format %q is not known", o.Format)
	}
	if o.ConfirmedBy == "" {
		return Result{}, errors.New("someone must confirm the right to use these files")
	}
	if err := Sweep(ctx, db); err != nil {
		return Result{}, err
	}
	// The lock shows that this load is alive. If the program crashes, PostgreSQL frees it.
	conn, err := db.Acquire(ctx)
	if err != nil {
		return Result{}, err
	}
	defer conn.Release()
	var id int32
	if err := conn.QueryRow(ctx, "SELECT nextval('load_id')").Scan(&id); err != nil {
		return Result{}, err
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1, $2)", database.LockLoad, id); err != nil {
		return Result{}, err
	}
	after := context.WithoutCancel(ctx)
	defer func() { _, _ = conn.Exec(after, "SELECT pg_advisory_unlock($1, $2)", database.LockLoad, id) }()
	if _, err := conn.Exec(ctx, "INSERT INTO load (id, format, file, state, confirmed_by) VALUES ($1, $2, $3, 'running', $4)", id, o.Format, o.File, o.ConfirmedBy); err != nil {
		return Result{}, err
	}

	l := &loader{db: db, id: id, format: o.Format, members: map[[2]int32]struct{}{}, notes: []string{}}
	l.ctx, l.cancel = context.WithCancelCause(ctx)
	defer l.cancel(nil)
	set.Read = func(n int) { l.done.Add(int64(n)) }
	ticks := make(chan struct{})
	go func() {
		defer close(ticks)
		l.report(conn, o.Progress)
	}()
	pairs, err := l.run(func() error { return read(set, o.Source, l) })
	if cause := context.Cause(l.ctx); err != nil && cause != nil {
		err = cause // the first error, not what followed from it
	}
	l.cancel(nil)
	l.writers.Wait()
	<-ticks
	if err != nil {
		state := "failed"
		if errors.Is(err, ErrStopped) || errors.Is(err, context.Canceled) {
			state, err = "stopped", ErrStopped
		}
		undone, clean := l.undo(after, state, err.Error())
		if clean != nil {
			return Result{Load: id}, errors.Join(err, clean)
		}
		if undone {
			return Result{Load: id}, err
		}
		// The last transaction was saved, and only the answer to that got lost.
	}
	r := Result{Load: id, Pairs: pairs, Notes: l.notes}
	for _, v := range l.versions {
		r.Versions = append(r.Versions, Version{v.URL, v.Version, v.concepts})
	}
	return r, nil
}

// report saves the progress twice a second, and notices when someone asks to stop.
func (l *loader) report(conn *pgxpool.Conn, fn func(Progress)) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		l.mu.Lock()
		stage := l.stage
		l.mu.Unlock()
		p := Progress{l.id, stage, l.done.Load(), l.total.Load()}
		if p.Total > 0 {
			p.Done = min(p.Done, p.Total)
		}
		if fn != nil {
			fn(p)
		}
		var stop bool
		// Without the context of the load: canceling a query would close the connection and its lock.
		err := conn.QueryRow(context.WithoutCancel(l.ctx), "UPDATE load SET stage = $2, done = $3, total = $4 WHERE id = $1 AND state = 'running' RETURNING stop", l.id, p.Stage, p.Done, p.Total).Scan(&stop)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) { // no rows: it was done a moment ago
			l.cancel(err)
		} else if stop {
			l.cancel(ErrStopped)
		}
		select {
		case <-l.ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (l *loader) run(read func() error) (pairs int, err error) {
	// PostgreSQL can still carry out a statement that was canceled here. So the tables are made only while
	// the load is running, and undo has to wait for them. Otherwise they could appear after it cleaned up.
	err = pgx.BeginFunc(l.ctx, l.db, func(tx pgx.Tx) error {
		var running bool
		if err := tx.QueryRow(l.ctx, "SELECT state = 'running' FROM load WHERE id = $1 FOR SHARE", l.id).Scan(&running); err != nil {
			return err
		}
		if !running {
			return ErrStopped
		}
		for _, t := range tables {
			// With the CHECK, PostgreSQL need not read the table again when it becomes a partition.
			if _, err := tx.Exec(l.ctx, fmt.Sprintf("CREATE TABLE %s (LIKE %s INCLUDING CONSTRAINTS, CONSTRAINT only_this_load CHECK (load_id = %d))", partition(t.name, l.id), t.name, l.id)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if err := read(); err != nil {
		return 0, err
	}
	if len(l.versions) == 0 && l.queues[tableResource] == nil && len(l.batches[tableResource]) == 0 {
		if len(l.notes) > 0 {
			return 0, fmt.Errorf("there is nothing to load: %s", l.notes[0])
		}
		return 0, errors.New("there is nothing to load")
	}
	if pairs, err = l.hierarchy(); err != nil {
		return 0, err
	}
	for i := range tables {
		if err := l.flush(i); err != nil {
			return 0, err
		}
		if l.queues[i] != nil {
			close(l.queues[i])
		}
	}
	l.writers.Wait()
	if err := context.Cause(l.ctx); err != nil {
		return 0, err
	}
	if err := l.index(); err != nil {
		return 0, err
	}
	return pairs, l.publish()
}

func (l *loader) hierarchy() (int, error) {
	if err := l.Stage("working out what is under what", int64(len(l.names))); err != nil {
		return 0, err
	}
	slices.SortFunc(l.edges, func(a, b graph.Edge) int {
		if a.Child != b.Child {
			return int(a.Child) - int(b.Child)
		}
		return int(a.Parent) - int(b.Parent)
	})
	l.edges = slices.Compact(l.edges)
	c, err := graph.New(len(l.names), l.edges, func(done int) error {
		l.done.Store(int64(done))
		return context.Cause(l.ctx)
	})
	if err != nil {
		return 0, err
	}
	const most = 50
	circles := c.Circles()
	for _, m := range circles[:min(len(circles), most)] {
		var list []string
		for _, i := range m[:min(len(m), most)] {
			list = append(list, l.names[i])
		}
		l.Note("%d codes are in a circle, so they count as equivalent: %v", len(m), list)
	}
	if len(circles) > most {
		l.Note("%d more circles are not listed", len(circles)-most)
	}
	if l.db == nil && c.Pairs() > maxSentPairs {
		return 0, ErrLarge
	}
	if err := l.Stage("saving what is under what", int64(c.Pairs())); err != nil {
		return 0, err
	}
	for _, e := range l.edges {
		if err := l.put(tableParent, l.id, e.Child, e.Parent); err != nil {
			return 0, err
		}
	}
	for code := range int32(len(l.names)) {
		err := l.put(tableAbove, l.id, code, code) // see migration 0004
		if err != nil {
			return 0, err
		}
		c.Above(code, func(a int32) bool {
			err = l.put(tableAbove, l.id, a, code)
			l.done.Add(1)
			return err == nil
		})
		if err != nil {
			return 0, err
		}
	}
	return c.Pairs(), nil
}

func (l *loader) index() error {
	n := 0
	for _, t := range tables {
		n += len(t.indexes) + 1
	}
	if err := l.Stage("making the indexes", int64(n)); err != nil {
		return err
	}
	g, ctx := errgroup.WithContext(l.ctx)
	g.SetLimit(4)
	for _, t := range tables {
		for i, x := range t.indexes {
			g.Go(func() error {
				defer l.done.Add(1)
				unique, isUnique := "", len(x) > 6 && x[:6] == "UNIQUE"
				if isUnique {
					unique, x = "UNIQUE", x[6:]
				}
				// With names, because PostgreSQL can choose the same one for two that it makes at once.
				table := partition(t.name, l.id)
				_, err := l.db.Exec(ctx, fmt.Sprintf("CREATE %s INDEX %s_%d ON %s %s", unique, table, i, table, x))
				return err
			})
		}
	}
	if err := g.Wait(); err != nil {
		return err
	}
	for _, t := range tables {
		if _, err := l.db.Exec(l.ctx, "ANALYZE "+partition(t.name, l.id)); err != nil {
			return err
		}
		l.done.Add(1)
	}
	return nil
}

// publish shows everything at once.
func (l *loader) publish() error {
	if err := l.Stage("finishing", 0); err != nil {
		return err
	}
	return exclusively(l.ctx, l.db, func(tx pgx.Tx) error {
		// The last chance to stop. After this, the load is done.
		tag, err := tx.Exec(l.ctx, "UPDATE load SET state = 'done', stage = '', done = 0, total = 0, notes = $2, ended = now() WHERE id = $1 AND NOT stop", l.id, l.notes)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrStopped
		}
		for _, v := range l.versions {
			_, err := tx.Exec(l.ctx, `INSERT INTO version (id, load_id, url, version, title, language, content, hierarchy, unsure, case_sensitive, notice, concepts, properties, meanings, supplements, supplements_version, global, rules, searchable, mapped)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, true, true)`,
				v.id, l.id, v.URL, v.Version, v.Title, v.Language, v.Content, v.Hierarchy, append([]string{}, v.Unsure...), v.CaseSensitive, v.Notice, v.concepts, append([]string{}, slices.Sorted(maps.Keys(v.has))...), v.Meanings, v.Supplements, v.SupplementsVersion, v.Global, v.rules)
			var e *pgconn.PgError
			if errors.As(err, &e) && e.Code == "23505" {
				return already(v.System)
			}
			if err != nil {
				return err
			}
		}
		for _, t := range tables {
			if _, err := tx.Exec(l.ctx, fmt.Sprintf("ALTER TABLE %s ATTACH PARTITION %s FOR VALUES IN (%d)", t.name, partition(t.name, l.id), l.id)); err != nil {
				return err
			}
		}
		return nil
	})
}

func already(s source.System) error {
	return fmt.Errorf("%s version %q is loaded already; remove that load first if you want to replace it", s.URL, s.Version)
}

// exclusively runs a transaction that changes partitions. It waits only a moment for questions that are
// being answered, because all new questions would wait behind it, and then tries again.
func exclusively(ctx context.Context, db *pgxpool.Pool, fn func(pgx.Tx) error) error {
	for try := 1; ; try++ {
		err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '500ms'"); err != nil {
				return err
			}
			return fn(tx)
		})
		var e *pgconn.PgError
		if !errors.As(err, &e) || e.Code != "55P03" && e.Code != "40P01" || try == 60 {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(time.Second):
		}
	}
}

// undo removes what a failed load left behind. It returns false, and removes nothing, if the load was
// done after all.
func (l *loader) undo(ctx context.Context, state, why string) (bool, error) {
	undone := false
	err := exclusively(ctx, l.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE load SET state = $2, error = $3, notes = $4, ended = now() WHERE id = $1 AND state = 'running'", l.id, state, why, l.notes)
		if undone = tag.RowsAffected() > 0; err != nil || !undone {
			return err
		}
		return dropTables(ctx, tx, l.id)
	})
	return undone, err
}

func dropTables(ctx context.Context, tx pgx.Tx, load int32) error {
	for _, t := range tables {
		if _, err := tx.Exec(ctx, "DROP TABLE IF EXISTS "+partition(t.name, load)); err != nil {
			return err
		}
	}
	return nil
}

// Sweep finds loads whose program crashed, says so, and removes what they left behind.
func Sweep(ctx context.Context, db *pgxpool.Pool) error {
	rows, err := db.Query(ctx, "SELECT id FROM load WHERE state = 'running'")
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return err
	}
	for _, id := range ids {
		err := exclusively(ctx, db, func(tx pgx.Tx) error {
			var dead bool
			if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1, $2)", database.LockLoad, id).Scan(&dead); err != nil || !dead {
				return err
			}
			tag, err := tx.Exec(ctx, "UPDATE load SET state = 'interrupted', error = 'the program ended before the load was done', ended = now() WHERE id = $1 AND state = 'running'", id)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			return dropTables(ctx, tx, id)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Stop asks a running load to stop. It returns false if it is not running.
func Stop(ctx context.Context, db *pgxpool.Pool, id int32) (bool, error) {
	if err := Sweep(ctx, db); err != nil {
		return false, err
	}
	tag, err := db.Exec(ctx, "UPDATE load SET stop = true WHERE id = $1 AND state = 'running'", id)
	return tag.RowsAffected() > 0, err
}

// Remove removes everything that one load brought. It returns false if there is no such load.
func Remove(ctx context.Context, db *pgxpool.Pool, id int32) (bool, error) {
	found := false
	err := exclusively(ctx, db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE load SET state = 'removed' WHERE id = $1 AND state = 'done'", id)
		if err != nil {
			return err
		}
		if found = tag.RowsAffected() > 0; !found {
			return nil
		}
		if _, err := tx.Exec(ctx, "DELETE FROM version WHERE load_id = $1", id); err != nil {
			return err
		}
		return dropTables(ctx, tx, id)
	})
	return found, err
}

// What follows is source.Out.

func (l *loader) Stage(name string, size int64) error {
	l.mu.Lock()
	l.stage = name
	l.done.Store(0)
	l.total.Store(size)
	l.mu.Unlock()
	return context.Cause(l.ctx)
}

func (l *loader) Note(format string, args ...any) {
	l.notes = append(l.notes, fmt.Sprintf(format, args...))
}

func (l *loader) System(s source.System) (bool, error) {
	for _, x := range []string{s.URL, s.Version, s.Title, s.Language, s.Hierarchy, s.Notice, s.Supplements, s.SupplementsVersion} {
		if !utf8.ValidString(x) || slices.Contains([]byte(x), 0) {
			return false, errors.New("the description of the code system has characters that are not valid")
		}
	}
	if s.URL == "" || len(s.URL) > 1000 || len(s.Version) > 1000 {
		return false, errors.New("the address or version of the code system is empty or too long")
	}
	if l.db == nil {
		return l.sent(s)
	}
	var there bool
	if err := l.db.QueryRow(l.ctx, "SELECT EXISTS (SELECT FROM version WHERE url = $1 AND version = $2)", s.URL, s.Version).Scan(&there); err != nil {
		return false, err
	}
	if there {
		if l.format != "fhir" {
			return false, already(s)
		}
		// Packages often repeat what is in others.
		l.Note("%s version %q is loaded already, so the one in this package was left out", s.URL, s.Version)
		return false, nil
	}
	v := version{System: s, has: map[string]bool{}}
	for _, p := range s.Properties {
		v.has[p] = true
	}
	if err := l.db.QueryRow(l.ctx, "SELECT nextval('version_id')").Scan(&v.id); err != nil {
		return false, err
	}
	l.versions = append(l.versions, v)
	l.codes = map[string]int32{}
	return true, nil
}

func (l *loader) LeavesOut() bool { return l.db != nil }

func (l *loader) Has(code string) bool { _, ok := l.codes[code]; return ok }

func (l *loader) Concept(c source.Concept) error {
	if len(l.versions) == 0 {
		return errors.New("a code came before its code system")
	}
	if err := source.CheckCode(c.Code); err != nil {
		return err
	}
	if !source.CheckText(c.Display) {
		return errText
	}
	if l.Has(c.Code) {
		return errors.New("the code is there twice")
	}
	if len(l.names) >= MaxConcepts {
		return fmt.Errorf("there are more than %d codes", MaxConcepts)
	}
	v := &l.versions[len(l.versions)-1]
	n := int32(len(l.names))
	l.codes[c.Code] = n
	l.names = append(l.names, c.Code)
	v.concepts++
	l.displays = append(l.displays, hash(c.Display))
	if err := l.search(n, c.Display); err != nil {
		return err
	}
	return l.put(tableConcept, l.id, v.id, n, c.Code, c.Display, c.Inactive, c.Abstract, c.Place)
}

var (
	errText    = errors.New("it has a text that is too long or not valid")
	errMissing = errors.New("it uses a code that is not there")
)

func (l *loader) Name(code string, n source.Name) error {
	c, ok := l.codes[code]
	if !ok {
		return errMissing
	}
	if !source.CheckText(n.Text) || !source.CheckText(n.Kind) || !source.CheckText(n.Language) {
		return errText
	}
	// Definitions are long, and would be found by almost every word.
	if n.Kind != "definition" && n.Kind != source.SNOMEDDefinition && hash(n.Text) != l.displays[c] {
		if err := l.search(c, n.Text); err != nil {
			return err
		}
	}
	return l.put(tableName, l.id, c, n.Language, n.Kind, n.Text, n.Preferred, n.Acceptable)
}

var seed = maphash.MakeSeed()

func hash(s string) uint64 { return maphash.String(seed, s) }

func (l *loader) search(concept int32, name string) error {
	list := words.Split(name)
	if len(list) == 0 {
		return nil
	}
	v := pgtype.TSVector{Valid: true}
	for _, w := range list {
		v.Lexemes = append(v.Lexemes, pgtype.TSVectorLexeme{Word: w})
	}
	return l.put(tableSearch, l.id, concept, int32(utf8.RuneCountInString(name)), v)
}

func (l *loader) Property(code string, p source.Property) error {
	c, ok := l.codes[code]
	if !ok {
		return errMissing
	}
	if !source.CheckText(p.Value) || !source.CheckText(p.Code) {
		return errText
	}
	l.versions[len(l.versions)-1].has[p.Code] = true
	return l.put(tableProperty, l.id, c, p.Code, p.Kind, p.Value)
}

func (l *loader) Parent(child, parent string) error {
	c, ok := l.codes[child]
	p, also := l.codes[parent]
	if !ok || !also {
		return errMissing
	}
	if c != p {
		l.edges = append(l.edges, graph.Edge{Child: c, Parent: p})
	}
	return nil
}

func (l *loader) Relation(r source.Relation) error {
	from, ok := l.codes[r.Source]
	kind, also := l.codes[r.Type]
	if !ok || !also {
		return errMissing
	}
	if r.Target == "" {
		if !source.CheckText(r.Value) {
			return errText
		}
		return l.put(tableRelation, l.id, from, kind, nil, r.Value, int32(r.Group))
	}
	to, ok := l.codes[r.Target]
	if !ok {
		return errMissing
	}
	return l.put(tableRelation, l.id, from, kind, to, nil, int32(r.Group))
}

func (l *loader) Member(refset, code string) error {
	r, ok := l.codes[refset]
	c, also := l.codes[code]
	if !ok || !also {
		return errMissing
	}
	key := [2]int32{r, c}
	if _, twice := l.members[key]; twice { // a map has a line for each target
		return nil
	}
	l.members[key] = struct{}{}
	return l.put(tableMember, l.id, r, c)
}

func (l *loader) Rules(r source.Rules) { l.versions[len(l.versions)-1].rules = &r }

func (l *loader) Resource(r source.Resource) error {
	if !utf8.Valid(r.JSON) || !source.CheckText(r.URL) || !source.CheckText(r.Version) {
		return errText
	}
	return l.put(tableResource, l.id, r.Type, r.URL, r.Version, string(r.JSON))
}

// Map saves a map.
func (l *loader) Map(m source.Map) (int, error) {
	groups, err := json.Marshal(append([]source.MapGroup{}, m.Groups...))
	if err != nil {
		return 0, err
	}
	for _, s := range []string{m.URL, m.Version, m.SourceSet, m.TargetSet, string(groups)} {
		if !utf8.ValidString(s) || strings.Contains(s, "\x00") || strings.Contains(s, `\u0000`) {
			return 0, errText
		}
	}
	id := l.maps
	l.maps++
	return id, l.put(tableMap, l.id, int32(id), m.URL, m.Version, m.SourceSet, m.TargetSet, m.Refused, groups)
}

// Mapping saves one match. Its codes can be from code systems that are not loaded.
func (l *loader) Mapping(m source.Mapping) error {
	for _, c := range []string{m.Code, m.Target} {
		if c == "" {
			continue
		}
		if err := source.CheckCode(c); err != nil {
			return err
		}
	}
	if !source.CheckText(m.Display) || !source.CheckText(m.Comment) {
		return errText
	}
	var products []byte
	if len(m.Products) > 0 {
		var err error
		if products, err = json.Marshal(m.Products); err != nil {
			return err
		}
		if strings.Contains(string(products), `\u0000`) {
			return errText
		}
	}
	return l.put(tableMapping, l.id, int32(m.Map), int32(m.Group), m.Code, m.Target, m.Display, m.Equivalence, m.Comment, m.Depends, products)
}

// put hands a line to the writer of its table. Lines go in groups, because handing them over one at a
// time takes longer than writing them.
func (l *loader) put(table int, values ...any) error {
	l.batches[table] = append(l.batches[table], values)
	if l.db == nil || len(l.batches[table]) < 1000 && table != tableResource {
		return nil
	}
	return l.flush(table)
}

func (l *loader) flush(table int) error {
	batch := l.batches[table]
	if len(batch) == 0 {
		return nil
	}
	l.batches[table] = nil
	if l.queues[table] == nil {
		l.queues[table] = make(chan [][]any, 4)
		l.writers.Add(1)
		go l.write(table, l.queues[table])
	}
	select {
	case l.queues[table] <- batch:
		return nil
	case <-l.ctx.Done():
		return context.Cause(l.ctx)
	}
}

func (l *loader) write(table int, queue chan [][]any) {
	defer l.writers.Done()
	var batch [][]any
	next := func() ([]any, error) {
		if len(batch) == 0 {
			select {
			case more, ok := <-queue:
				if !ok {
					return nil, nil
				}
				batch = more
			case <-l.ctx.Done():
				return nil, context.Cause(l.ctx)
			}
		}
		one := batch[0]
		batch = batch[1:]
		return one, nil
	}
	t := tables[table]
	if _, err := l.db.CopyFrom(l.ctx, pgx.Identifier{partition(t.name, l.id)}, t.columns, pgx.CopyFromFunc(next)); err != nil {
		l.cancel(fmt.Errorf("the database could not save the %s table: %w", t.name, err))
	}
}
