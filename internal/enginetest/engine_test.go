// Package enginetest checks this server with the real OpenFMR engine as the one that asks.
package enginetest

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr-terminology/internal/archive"
	"github.com/openfmr/openfmr-terminology/internal/database"
	"github.com/openfmr/openfmr-terminology/internal/load"
	"github.com/openfmr/openfmr-terminology/internal/sample"
	"github.com/openfmr/openfmr-terminology/internal/server"
	"github.com/openfmr/openfmr-terminology/internal/source"
	"github.com/openfmr/openfmr-terminology/internal/testdb"
)

const (
	sct     = "http://snomed.info/sct"
	mms     = "http://id.who.int/icd/release/11/mms"
	profile = "http://example.org/StructureDefinition/finding"
)

func TestEngine(t *testing.T) {
	program := os.Getenv("OPENFMR_ENGINE")
	if program == "" {
		t.Skip("set OPENFMR_ENGINE to the engine's program, or run scripts/test-engine.sh")
	}
	db, address := testdb.New(t)
	top, small := t.TempDir(), t.TempDir()
	if err := (sample.SNOMED{Concepts: 400, Date: "20260101"}).Write(top); err != nil {
		t.Fatal(err)
	}
	if err := sample.Small(small); err != nil {
		t.Fatal(err)
	}
	loadIt(t, db, "snomed", top, source.Options{Complete: true})
	sets := t.TempDir()
	_ = os.WriteFile(filepath.Join(sets, "a.json"), []byte(`{"resourceType":"ValueSet","status":"active","url":"http://example.org/remote","compose":{"include":[{"system":"`+sct+`","filter":[{"property":"concept","op":"is-a","value":"`+sample.ID(1, "10")+`"}]}]}}`), 0o600)
	loadIt(t, db, "fhir", sets, source.Options{})
	read, err := database.OpenToRead(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	const token = "made-up-token-of-a-test"
	terms := httptest.NewServer((&server.Server{DB: read, Log: slog.New(slog.DiscardHandler), Token: token}).Handler())
	defer terms.Close()

	e := startEngine(t, program, terms.URL+"/fhir", token)
	inside := func(ancestor string, yes bool) string {
		var c string
		err := db.QueryRow(t.Context(), `SELECT c.code FROM concept c WHERE NOT c.inactive AND c.code <> $1 AND length(c.code) < 14 AND $2 = EXISTS (
			SELECT FROM above a JOIN concept p ON p.id = a.ancestor AND p.load_id = a.load_id WHERE a.load_id = c.load_id AND a.concept = c.id AND p.code = $1) ORDER BY c.id DESC LIMIT 1`, ancestor, yes).Scan(&c)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	named := `,"meta":{"profile":["` + profile + `"]}`
	coded := func(name, system, code string) string {
		one := fmt.Sprintf(`{"coding":[{"system":%q,"code":%q}]}`, system, code)
		if name == "bodySite" {
			one = "[" + one + "]"
		}
		return fmt.Sprintf(`,%q:%s`, name, one)
	}
	wrong, unknown := "error invalid", "warning not-supported"
	one := sample.ID(1, "10")
	e.validate(coded("code", sct, sample.ID(5, "10")), "")
	e.validate(coded("code", sct, sample.ID(49, "10")), "") // inactive
	e.validate(coded("code", sct, "1234567890"), wrong)
	e.validate(coded("code", mms, "ZZ10"), unknown) // not loaded yet
	e.validate(named+coded("bodySite", sct, inside(one, true)), "")
	e.validate(named+coded("bodySite", sct, inside(one, false)), wrong)
	e.validate(named+coded("severity", sct, inside(one, true)), "")
	e.validate(named+coded("severity", sct, inside(one, false)), wrong)

	// While another version is being loaded, the answers stay right.
	next := t.TempDir()
	if err := (sample.SNOMED{Concepts: 20000, Date: "20260701"}).Write(next); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); loadIt(t, db, "snomed", next, source.Options{Complete: true}) }()
	n := 0
	for loading := true; loading; n++ {
		select {
		case <-done:
			loading = false
		default:
		}
		e.validate(coded("code", sct, sample.ID(100+n%200, "10")), "")
		e.validate(coded("code", sct, fmt.Sprint(1_000_000_000+n)), wrong)
	}
	if n < 5 {
		t.Errorf("only %d questions were asked while loading", n)
	}
	e.validate(coded("code", sct, sample.ID(15000, "10")), "") // only in the new version

	// Stopped: nobody knows, and no record is refused.
	terms.CloseClientConnections()
	terms.Close()
	e.validate(coded("code", sct, sample.ID(350, "10")), unknown)
	e.validate(coded("code", sct, "1234567899"), unknown)
}

func loadIt(t *testing.T, db *pgxpool.Pool, format, name string, o source.Options) {
	set, err := archive.Open(name)
	if err != nil {
		t.Error(err)
		return
	}
	defer set.Close()
	if _, err := load.Run(t.Context(), db, set, load.Options{Format: format, File: "x", ConfirmedBy: "Made-up tester", Source: o}); err != nil {
		t.Error(err)
	}
}

type engine struct {
	t           *testing.T
	url, bearer string
}

// startEngine starts the engine for development. That uses a database with a fixed name, so it refuses
// to run where one exists already.
func startEngine(t *testing.T, program, terms, token string) *engine {
	t.Helper()
	admin := os.Getenv("OPENFMR_TERMINOLOGY_TEST_URL")
	conn, err := pgx.Connect(t.Context(), admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var there bool
	if err := conn.QueryRow(t.Context(), "SELECT EXISTS (SELECT FROM pg_database WHERE datname = 'openfmr_dev')").Scan(&there); err != nil {
		t.Fatal(err)
	}
	if there {
		t.Fatal("this PostgreSQL server already has a database openfmr_dev, which could be somebody's; use an empty server")
	}
	t.Cleanup(func() {
		ctx := context.Background()
		if conn, err := pgx.Connect(ctx, admin); err == nil {
			defer conn.Close(ctx)
			_, _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS openfmr_dev WITH (FORCE)")
		}
	})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	owner, _ := url.Parse(admin)
	owner.User, owner.Path = url.UserPassword("openfmr_owner", "openfmr-dev"), "/openfmr_dev"
	env := append(os.Environ(), "OPENFMR_ADMIN_DATABASE_URL="+admin, "OPENFMR_OWNER_DATABASE_URL="+owner.String(), "OPENFMR_TERMINOLOGY_URL="+terms, "OPENFMR_TERMINOLOGY_TOKEN="+token)
	var logs bytes.Buffer
	c := exec.Command(program, "dev", "-port", fmt.Sprint(port))
	c.Env, c.Stdout, c.Stderr = env, &logs, &logs
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Process.Signal(os.Interrupt)
		_ = c.Wait()
		if t.Failed() {
			t.Logf("the engine said:\n%.3000s", logs.String())
		}
	})
	e := &engine{t: t, url: fmt.Sprintf("http://127.0.0.1:%d", port)}
	for start := time.Now(); ; time.Sleep(100 * time.Millisecond) {
		if r, err := http.Get(e.url + "/readyz"); err == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				break
			}
		}
		if time.Since(start) > 40*time.Second {
			t.Fatal("the engine did not start")
		}
	}

	pkg := filepath.Join(t.TempDir(), "made-up.tgz")
	if err := os.WriteFile(pkg, tgz(t, map[string]string{
		"package.json": `{"name":"made.up","version":"1.0.0","fhirVersions":["4.0.1"]}`,
		"finding.json": `{"resourceType":"StructureDefinition","url":"` + profile + `","name":"Finding","status":"active","kind":"resource","abstract":false,"type":"Condition","baseDefinition":"http://hl7.org/fhir/StructureDefinition/Condition","derivation":"constraint","snapshot":{"element":[{"id":"Condition","path":"Condition","min":0,"max":"*"},
			{"id":"Condition.bodySite","path":"Condition.bodySite","min":0,"max":"*","binding":{"strength":"required","valueSet":"http://example.org/known"}},
			{"id":"Condition.severity","path":"Condition.severity","min":0,"max":"1","binding":{"strength":"required","valueSet":"http://example.org/remote"}}]}}`,
		"known.json": `{"resourceType":"ValueSet","status":"active","url":"http://example.org/known","compose":{"include":[{"system":"` + sct + `","filter":[{"property":"concept","op":"is-a","value":"` + sample.ID(1, "10") + `"}]}]}}`,
	}), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"package", "add", pkg}, {"package", "use", "-slug", "demo", "made.up@1.0.0"}} {
		c := exec.Command(program, args...)
		c.Env = env
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
	}
	r, err := http.Post(e.url+"/dev/token", "application/x-www-form-urlencoded", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(bufio.NewReader(r.Body))
	var answer struct {
		Token string `json:"access_token"`
	}
	if json.Unmarshal(b, &answer) != nil || answer.Token == "" {
		answer.Token = strings.TrimSpace(string(b))
	}
	e.bearer = answer.Token
	return e
}

func tgz(t *testing.T, files map[string]string) []byte {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for name, text := range files {
		if err := w.WriteHeader(&tar.Header{Name: "package/" + name, Mode: 0o600, Size: int64(len(text))}); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(text))
	}
	_ = w.Close()
	_ = z.Close()
	return b.Bytes()
}

// validate asks the engine to check a Condition, and compares what it says about codes.
func (e *engine) validate(more, want string) {
	e.t.Helper()
	body := `{"resourceType":"Condition","subject":{"display":"Made-up patient"}` + more + `}`
	r, _ := http.NewRequest("POST", e.url+"/demo/fhir/Condition/$validate", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+e.bearer)
	r.Header.Set("Content-Type", "application/fhir+json")
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	var o struct {
		Issue []struct{ Severity, Code string }
	}
	if err := json.Unmarshal(b, &o); err != nil || res.StatusCode != 200 {
		e.t.Fatalf("%d %s", res.StatusCode, b)
	}
	var got []string
	for _, i := range o.Issue {
		if i.Severity != "information" {
			got = append(got, i.Severity+" "+i.Code)
		}
	}
	if strings.Join(got, ", ") != want {
		e.t.Errorf("%s:\n%q, not %q: %s", body, got, want, b)
	}
}
