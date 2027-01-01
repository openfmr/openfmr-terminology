// Package store reads loaded code systems.
package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr-terminology/internal/load"
)

// Version is a loaded version of a code system.
type Version struct {
	ID, LoadID                                        int32
	URL, Version, Title, Language, Content, Hierarchy string
	Unsure                                            []string
	Notice                                            string
	Concepts                                          int32
}

// Versions lists what is loaded.
func Versions(ctx context.Context, db *pgxpool.Pool) ([]Version, error) {
	rows, err := db.Query(ctx, "SELECT id, load_id, url, version, title, language, content, hierarchy, unsure, notice, concepts FROM version ORDER BY url, version")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Version])
}

// Load is one load, also one that failed or was removed.
type Load struct {
	ID                         int32
	Format, File, State, Stage string
	Done, Total                int64
	Started                    time.Time
	Ended                      *time.Time
	ConfirmedBy, Error         string
	Notes                      []string
}

// Loads lists the newest loads, newest first.
func Loads(ctx context.Context, db *pgxpool.Pool) ([]Load, error) {
	if err := load.Sweep(ctx, db); err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, "SELECT id, format, file, state, stage, done, total, started, ended, confirmed_by, error, notes FROM load ORDER BY id DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Load])
}

// Loaded has the versions that are loaded, and the names of their files. A release from a publisher's
// list has its version as the name.
func Loaded(ctx context.Context, db *pgxpool.Pool) (map[string]bool, error) {
	rows, err := db.Query(ctx, "SELECT version FROM version UNION SELECT file FROM load WHERE state = 'done'")
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	all := map[string]bool{}
	for _, v := range list {
		all[v] = true
	}
	return all, err
}

// Closure is a table that another program keeps with $closure.
type Closure struct {
	Name    string
	Codes   int32
	Changed time.Time
}

// Closures lists the tables, the one that was not changed for the longest time first.
func Closures(ctx context.Context, db *pgxpool.Pool) ([]Closure, error) {
	rows, err := db.Query(ctx, "SELECT name, codes, changed FROM closure ORDER BY changed, name")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Closure])
}

// ForgetClosure removes a table, and reports whether there was one.
func ForgetClosure(ctx context.Context, db *pgxpool.Pool, name string) (bool, error) {
	tag, err := db.Exec(ctx, "DELETE FROM closure WHERE name = $1", name)
	return tag.RowsAffected() > 0, err
}

// Concept is a code in one version.
type Concept struct {
	Version, Display          string
	Inactive, Abstract, Place bool
	Parents, Above, Below     int32
	Names                     []string
}

// Find finds a code in every loaded version of a code system.
func Find(ctx context.Context, db *pgxpool.Pool, url, code string) ([]Concept, error) {
	rows, err := db.Query(ctx, `
		SELECT v.version, c.display, c.inactive, c.abstract, c.place,
			(SELECT count(*)::int FROM parent p WHERE p.load_id = v.load_id AND p.child = c.id),
			(SELECT count(*)::int FROM above a WHERE a.load_id = v.load_id AND a.concept = c.id AND a.ancestor <> c.id),
			(SELECT count(*)::int FROM above a WHERE a.load_id = v.load_id AND a.ancestor = c.id AND a.concept <> c.id),
			ARRAY(SELECT concat_ws(' ', nullif(n.language, ''), n.value) FROM name n WHERE n.load_id = v.load_id AND n.concept = c.id ORDER BY 1 LIMIT 50)
		FROM version v JOIN concept c ON c.load_id = v.load_id AND c.version_id = v.id
		WHERE v.url = $1 AND c.code = $2 ORDER BY v.version`, url, code)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Concept])
}

// SetDefault chooses the version that answers when none is named.
func SetDefault(ctx context.Context, db *pgxpool.Pool, url, version string) error {
	_, err := db.Exec(ctx, "INSERT INTO default_version (url, version) VALUES ($1, $2) ON CONFLICT (url) DO UPDATE SET version = $2", url, version)
	return err
}

// ForgetDefault undoes SetDefault.
func ForgetDefault(ctx context.Context, db *pgxpool.Pool, url string) error {
	_, err := db.Exec(ctx, "DELETE FROM default_version WHERE url = $1", url)
	return err
}

// Defaults returns the chosen version of each code system.
func Defaults(ctx context.Context, db *pgxpool.Pool) (map[string]string, error) {
	rows, err := db.Query(ctx, "SELECT url, version FROM default_version")
	if err != nil {
		return nil, err
	}
	all, url, version := map[string]string{}, "", ""
	_, err = pgx.ForEachRow(rows, []any{&url, &version}, func() error { all[url] = version; return nil })
	return all, err
}

// Map is a loaded map between code systems.
type Map struct {
	LoadID       int32
	URL, Version string
	Matches      int
	From, To     string
	Refused      string // why it can't be used
}

// Maps lists the loaded maps.
func Maps(ctx context.Context, db *pgxpool.Pool) ([]Map, error) {
	const systems = "(SELECT coalesce(string_agg(DISTINCT coalesce(nullif(g->>'%[1]s', ''), 'not known'), ' '), '') FROM jsonb_array_elements(m.groups) g)"
	rows, err := db.Query(ctx, fmt.Sprintf("SELECT m.load_id, m.url, m.version, coalesce(n.count, 0)::int, "+systems+", "+strings.ReplaceAll(systems, "%[1]s", "%[2]s")+`, m.refused
		FROM concept_map m LEFT JOIN (SELECT load_id, map, count(*) FROM mapping GROUP BY 1, 2) n ON n.load_id = m.load_id AND n.map = m.id
		ORDER BY m.url, m.version, m.load_id`, "source", "target"))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Map])
}
