// Package store reads loaded code systems.
package store

import (
	"context"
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
			(SELECT count(*)::int FROM above a WHERE a.load_id = v.load_id AND a.concept = c.id),
			(SELECT count(*)::int FROM above a WHERE a.load_id = v.load_id AND a.ancestor = c.id),
			ARRAY(SELECT concat_ws(' ', nullif(n.language, ''), n.value) FROM name n WHERE n.load_id = v.load_id AND n.concept = c.id ORDER BY 1 LIMIT 50)
		FROM version v JOIN concept c ON c.load_id = v.load_id AND c.version_id = v.id
		WHERE v.url = $1 AND c.code = $2 ORDER BY v.version`, url, code)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Concept])
}
