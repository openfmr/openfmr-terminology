// Package testdb gives each test an empty database on a real PostgreSQL server.
package testdb

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr-terminology/internal/database"
)

// New creates a database with all tables. It is dropped when the test ends. Without
// OPENFMR_TERMINOLOGY_TEST_URL the test is skipped; scripts/test.sh sets it.
func New(t testing.TB) (*pgxpool.Pool, string) {
	t.Helper()
	admin := os.Getenv("OPENFMR_TERMINOLOGY_TEST_URL")
	if admin == "" {
		t.Skip("needs PostgreSQL: run scripts/test.sh")
	}
	ctx := context.Background()
	name := "test_" + strings.ToLower(rand.Text())
	run := func(sql string) {
		conn, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	run("CREATE DATABASE " + name)
	t.Cleanup(func() { run("DROP DATABASE " + name + " WITH (FORCE)") })
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	db, err := database.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := database.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	return db, u.String()
}
