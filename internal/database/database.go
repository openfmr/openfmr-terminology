// Package database creates the tables.
package database

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var files embed.FS

// Locks that all copies of the program share. The first number says what for.
const (
	LockMigrate = 0x0F_7E_01
	LockLoad    = 0x0F_7E_02 // the second number is the load
)

// Migrate brings the tables up to date and returns the names of the steps it took.
func Migrate(ctx context.Context, db *pgxpool.Pool) ([]string, error) {
	var done []string
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1, 0)", LockMigrate); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS migration (name text PRIMARY KEY, at timestamptz NOT NULL DEFAULT now())"); err != nil {
			return err
		}
		list, err := fs.ReadDir(files, "migrations")
		if err != nil {
			return err
		}
		for _, f := range list {
			tag, err := tx.Exec(ctx, "INSERT INTO migration (name) VALUES ($1) ON CONFLICT DO NOTHING", f.Name())
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			sql, err := files.ReadFile("migrations/" + f.Name())
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("%s: %w", f.Name(), err)
			}
			done = append(done, f.Name())
		}
		return nil
	})
	return done, err
}

// Open connects to the database.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	c, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("the address of the database is not valid")
	}
	c.MaxConns = max(c.MaxConns, 16) // a load writes to several tables at once
	db, err := pgxpool.NewWithConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// OpenToRead connects in a way that can change nothing, and gives up on slow questions.
func OpenToRead(ctx context.Context, url string) (*pgxpool.Pool, error) {
	return openToAnswer(ctx, url, "on")
}

// OpenToChange connects like OpenToRead, but can also change something.
func OpenToChange(ctx context.Context, url string) (*pgxpool.Pool, error) {
	return openToAnswer(ctx, url, "off")
}

func openToAnswer(ctx context.Context, url, readOnly string) (*pgxpool.Pool, error) {
	c, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("the address of the database is not valid")
	}
	c.ConnConfig.RuntimeParams["default_transaction_read_only"] = readOnly
	c.ConnConfig.RuntimeParams["statement_timeout"] = "3000"
	// With the 4 MB that PostgreSQL starts with, listing a value set with 300,000 codes takes twice as long.
	c.ConnConfig.RuntimeParams["work_mem"] = "32MB"
	// Some builds of PostgreSQL compile a long question before they answer it. These are too short for that.
	c.ConnConfig.RuntimeParams["jit"] = "off"
	c.ConnConfig.ConnectTimeout = 2 * time.Second
	// Each value set makes questions of its own, so keeping their plans would only use memory.
	c.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeCacheDescribe
	db, err := pgxpool.NewWithConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// Current reports whether all migrations were done.
func Current(ctx context.Context, db *pgxpool.Pool) (bool, error) {
	list, err := fs.ReadDir(files, "migrations")
	if err != nil {
		return false, err
	}
	var there bool
	if err := db.QueryRow(ctx, "SELECT to_regclass('migration') IS NOT NULL").Scan(&there); err != nil || !there {
		return false, err
	}
	err = db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM migration WHERE name = $1)", list[len(list)-1].Name()).Scan(&there)
	return there, err
}
