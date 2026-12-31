package load

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr-terminology/internal/archive"
	"github.com/openfmr/openfmr-terminology/internal/database"
	"github.com/openfmr/openfmr-terminology/internal/sample"
	"github.com/openfmr/openfmr-terminology/internal/source"
	"github.com/openfmr/openfmr-terminology/internal/testdb"
)

const sct = "http://snomed.info/sct"

func run(t *testing.T, db *pgxpool.Pool, format, name string, o source.Options) (Result, error) {
	t.Helper()
	return runWith(t.Context(), t, db, format, name, o, nil)
}

func runWith(ctx context.Context, t *testing.T, db *pgxpool.Pool, format, name string, o source.Options, progress func(Progress)) (Result, error) {
	t.Helper()
	set, err := archive.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	return Run(ctx, db, set, Options{Format: format, File: filepath.Base(name), ConfirmedBy: "Made-up tester", Source: o, Progress: progress})
}

func value[T any](t *testing.T, db *pgxpool.Pool, sql string, args ...any) T {
	t.Helper()
	var v T
	if err := db.QueryRow(t.Context(), sql, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return v
}

func release(t *testing.T, s sample.SNOMED) string {
	t.Helper()
	dir := t.TempDir()
	if err := s.Write(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func small(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := sample.Small(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// leftovers counts the partitions of a load.
func leftovers(t *testing.T, db *pgxpool.Pool, id int32) int {
	return value[int](t, db, "SELECT count(*)::int FROM pg_class WHERE relkind = 'r' AND relname LIKE '%\\_l'||$1::text", fmt.Sprint(id))
}

func TestSNOMED(t *testing.T) {
	t.Parallel()
	db, _ := testdb.New(t)
	first, err := run(t, db, "snomed", release(t, sample.SNOMED{Concepts: 3000, Date: "20260101", Circle: true}), source.Options{Complete: true})
	if err != nil {
		t.Fatal(err)
	}
	second, err := run(t, db, "snomed", release(t, sample.SNOMED{Concepts: 3000, Extra: 10, Date: "20260701"}), source.Options{Complete: true, Language: "es"})
	if err != nil {
		t.Fatal(err)
	}
	if v := first.Versions[0]; v.Version != sct+"/900000000000207008/version/20260101" || v.Concepts != 3007 {
		t.Errorf("wrong version: %+v", v)
	}
	if len(first.Notes) != 1 || !strings.Contains(first.Notes[0], "3 codes are in a circle") {
		t.Errorf("the circle is not in the report: %q", first.Notes)
	}
	for _, r := range []Result{first, second} {
		// Fast against slow: PostgreSQL walks up the parents itself.
		wrong := value[int](t, db, `
			WITH RECURSIVE slow (concept, ancestor) AS (
				SELECT child, parent FROM parent WHERE load_id = $1
				UNION SELECT s.concept, p.parent FROM slow s JOIN parent p ON p.load_id = $1 AND p.child = s.ancestor),
			fast AS (SELECT concept, ancestor FROM above WHERE load_id = $1 AND ancestor <> concept),
			clean AS (SELECT * FROM slow WHERE concept <> ancestor)
			SELECT ((SELECT count(*) FROM (TABLE clean EXCEPT TABLE fast) x) + (SELECT count(*) FROM (TABLE fast EXCEPT TABLE clean) x))::int`, r.Load)
		if wrong != 0 {
			t.Errorf("load %d: %d pairs are wrong", r.Load, wrong)
		}
		if n := value[int](t, db, "SELECT (count(*) - (SELECT count(*) FROM concept WHERE load_id = $1))::int FROM above WHERE load_id = $1", r.Load); n != r.Pairs || n < 3000 {
			t.Errorf("%d pairs, but the result says %d", n, r.Pairs)
		}
	}
	// Side by side: a code of the newer release is only there, and each has its own language.
	where := "SELECT count(*)::int FROM version v JOIN concept c ON c.load_id = v.load_id AND c.version_id = v.id WHERE c.code = $1"
	if n := value[int](t, db, where, sample.ID(3005, "10")); n != 1 {
		t.Errorf("a new code is in %d versions", n)
	}
	if n := value[int](t, db, where, sample.ID(5, "10")); n != 2 {
		t.Errorf("an old code is in %d versions", n)
	}
	display := "SELECT display FROM concept WHERE load_id = $1 AND code = $2"
	if d := value[string](t, db, display, first.Load, sample.ID(3, "10")); !strings.HasPrefix(d, "Made-up") || strings.HasSuffix(d, ")") {
		t.Errorf("display %q", d)
	}
	if d := value[string](t, db, display, second.Load, sample.ID(3, "10")); d != "Hallazgo inventado número 3" {
		t.Errorf("display %q", d)
	}
	if d := value[string](t, db, display, second.Load, sample.ID(4, "10")); !strings.HasPrefix(d, "Made-up") {
		t.Errorf("a code without a name in this language has the display %q", d)
	}
	for sql, want := range map[string]int{
		"SELECT count(*)::int FROM concept WHERE load_id = $1 AND inactive":        60,
		"SELECT count(*)::int FROM relation WHERE load_id = $1 AND value = '#5.5'": 29,
		"SELECT count(*)::int FROM name WHERE load_id = $1 AND language = 'es'":    1000,
	} {
		if n := value[int](t, db, sql, first.Load); n != want {
			t.Errorf("%s: %d, not %d", sql, n, want)
		}
	}
	if n := value[int](t, db, "SELECT count(*)::int FROM member WHERE load_id = $1", first.Load); n < 200 {
		t.Errorf("%d members", n)
	}

	if _, err := run(t, db, "snomed", release(t, sample.SNOMED{Concepts: 100, Date: "20260101"}), source.Options{Complete: true}); err == nil || !strings.Contains(err.Error(), "loaded already") {
		t.Errorf("the same version was loaded twice: %v", err)
	}
	if ok, err := Remove(t.Context(), db, first.Load); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := Remove(t.Context(), db, first.Load); ok {
		t.Error("it was removed twice")
	}
	if n := leftovers(t, db, first.Load); n != 0 {
		t.Errorf("%d tables were left", n)
	}
	if n := value[int](t, db, where, sample.ID(5, "10")); n != 1 {
		t.Errorf("after removing one version a code is in %d", n)
	}
}

func TestOtherFormats(t *testing.T) {
	t.Parallel()
	db, _ := testdb.New(t)
	dir := small(t)
	csv := source.CSV{Code: "code", Display: "text", Parent: "up", Only: map[string]string{"use": "yes"}}
	for _, x := range []struct {
		format, file string
		o            source.Options
		concepts     int
		pairs        int
	}{
		{"loinc", "loinc", source.Options{Version: "9.99"}, 9, 5},
		{"icd11", "icd11", source.Options{}, 7, 12},
		{"icd10", "icd10/madeup.xml", source.Options{URL: "http://example.org/icd"}, 5, 8},
		{"csv", "csv/codes.csv", source.Options{URL: "http://example.org/animals", Version: "1", CSV: csv}, 3, 2},
		{"fhir", "fhir", source.Options{}, 5, 3},
	} {
		r, err := run(t, db, x.format, filepath.Join(dir, x.file), x.o)
		if err != nil {
			t.Fatalf("%s: %v", x.format, err)
		}
		n := 0
		for _, v := range r.Versions {
			n += v.Concepts
		}
		if n != x.concepts || r.Pairs != x.pairs {
			t.Errorf("%s: %d codes and %d pairs, not %d and %d", x.format, n, r.Pairs, x.concepts, x.pairs)
		}
	}
	for sql, want := range map[string]string{
		"SELECT version FROM version WHERE url LIKE '%icd/release%'":                                                                                   "2026-01",
		"SELECT display FROM concept WHERE code = 'BlockL1-ZZ1' AND place AND abstract":                                                                `Made-up "quiet" diseases`,
		"SELECT value FROM property JOIN concept c ON c.id = concept AND c.load_id = property.load_id WHERE c.code = 'ZZ10' AND property.code = 'uri'": "http://id.who.int/icd/release/11/mms/9990003",
		"SELECT display FROM concept WHERE code = 'Entity-9990006' AND place":                                                                          "Made-up questionnaire",
		"SELECT unsure::text FROM version WHERE url = 'http://example.org/icd'":                                                                        "{Z99}",
		"SELECT display FROM concept WHERE code = 'Z98'":                                                                                               "Made-up fever Z99",
		"SELECT value FROM name WHERE kind = 'inclusion'":                                                                                              "fever: quiet & made up",
		"SELECT unsure::text FROM version WHERE url = 'http://loinc.org'":                                                                              "{LG}",
		"SELECT value FROM name WHERE language = 'es-ES'":                                                                                              "Inventina en suero",
		"SELECT content FROM version WHERE url = 'http://example.org/animals'":                                                                         "fragment",
		"SELECT display FROM concept WHERE code = 'B'":                                                                                                 "Made-up bird, small",
		"SELECT notice FROM version WHERE url = 'http://example.org/colours'":                                                                          "Made up",
		"SELECT value FROM property WHERE code = 'wavelength'":                                                                                         "700",
		"SELECT string_agg(code, ' ' ORDER BY code) FROM concept WHERE abstract AND code ~ '^c'":                                                       "colour",
		"SELECT hierarchy FROM version WHERE url = 'http://example.org/parts'":                                                                         "part-of",
		"SELECT url FROM resource WHERE type = 'ValueSet'":                                                                                             "http://example.org/vs/colours",
	} {
		if got := value[string](t, db, sql); got != want {
			t.Errorf("%s: %q, not %q", sql, got, want)
		}
	}
}

func TestDamagedFilesChangeNothing(t *testing.T) {
	t.Parallel()
	db, _ := testdb.New(t)
	edit := func(dir, part string, fn func(string) string) string {
		t.Helper()
		done := false
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.Contains(p, part) {
				b, _ := os.ReadFile(p)
				after := fn(string(b))
				if done = after != string(b); !done {
					t.Fatalf("%s was not changed", part)
				}
				_ = os.WriteFile(p, []byte(after), 0o600)
			}
			return nil
		})
		if !done {
			t.Fatalf("there is no %s", part)
		}
		return dir
	}
	rf2 := func() string { return release(t, sample.SNOMED{Concepts: 200, Date: "20260101"}) }
	cut := func(s string) string { return s[:len(s)-60] }
	replace := func(a, b string) func(string) string {
		return func(s string) string { return strings.Replace(s, a, b, 1) }
	}
	secret := "Made-up secret"
	for what, x := range map[string]struct {
		format, dir, says string
		o                 source.Options
	}{
		"a cut off RF2 file":    {"snomed", edit(rf2(), "Relationship_", cut), "columns", source.Options{Complete: true}},
		"an extension alone":    {"snomed", release(t, sample.SNOMED{Concepts: 200, Date: "20260101", Outside: true}), "without the international edition", source.Options{Complete: true}},
		"a wrong identifier":    {"snomed", edit(rf2(), "sct2_Concept_", replace("\n138875005", "\n"+secret)), "identifier", source.Options{Complete: true}},
		"text that is no UTF-8": {"icd11", edit(small(t), "SimpleTab", replace("fever", "fev\xffer")), "line 4", source.Options{}},
		"a missing ICD-11 line": {"icd11", edit(small(t), "SimpleTab", replace("- - Made-up fever", "- - - Made-up fever")), "line 4", source.Options{}},
		"a double LOINC code":   {"loinc", edit(small(t), "Loinc.csv", replace("99902-9", "99901-1")), "twice", source.Options{Version: "1"}},
		"broken XML":            {"icd10", edit(small(t), "madeup.xml", cut), "madeup.xml", source.Options{URL: "http://example.org/icd"}},
		"broken JSON":           {"fhir", edit(small(t), "CodeSystem-colours", cut), "JSON", source.Options{}},
		"a circle in a package that names a missing code": {"fhir", edit(small(t), "CodeSystem-colours", replace(`{"code": "wavelength", "valueInteger": 700}`, `{"code": "parent", "valueCode": "gone"}`)), "not there", source.Options{}},
		"a code system for a map that is not there":       {"snomed", rf2(), "no simple map", source.Options{Complete: true, MapSystems: map[string]string{"1": "http://example.org/x"}}},
		"no LOINC version": {"loinc", small(t), "-version", source.Options{}},
	} {
		dir := x.dir
		if x.format != "snomed" {
			dir = filepath.Join(dir, x.format)
		}
		r, err := run(t, db, x.format, dir, x.o)
		if err == nil || !strings.Contains(err.Error(), x.says) {
			t.Errorf("%s: %v", what, err)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error repeats the file: %v", what, err)
		}
		if s := value[string](t, db, "SELECT state FROM load WHERE id = $1", r.Load); s != "failed" {
			t.Errorf("%s: the load is %s", what, s)
		}
		if n := leftovers(t, db, r.Load); n != 0 {
			t.Errorf("%s: %d tables were left", what, n)
		}
	}
	if n := value[int](t, db, "SELECT count(*)::int FROM version"); n != 0 {
		t.Errorf("%d versions can be used", n)
	}
}

func TestStopAndCrash(t *testing.T) {
	t.Parallel()
	db, _ := testdb.New(t)
	old, err := run(t, db, "snomed", release(t, sample.SNOMED{Concepts: 200, Date: "20260101"}), source.Options{Complete: true})
	if err != nil {
		t.Fatal(err)
	}
	next := release(t, sample.SNOMED{Concepts: 20000, Date: "20260701"})

	// Someone else asks it to stop.
	asked := false
	r, err := runWith(t.Context(), t, db, "snomed", next, source.Options{Complete: true}, func(p Progress) {
		if !asked {
			asked = true
			if ok, err := Stop(context.Background(), db, p.Load); !ok || err != nil {
				t.Error(ok, err)
			}
		}
	})
	if !errors.Is(err, ErrStopped) || value[string](t, db, "SELECT state FROM load WHERE id = $1", r.Load) != "stopped" || leftovers(t, db, r.Load) != 0 {
		t.Errorf("not stopped cleanly: %v", err)
	}

	// Ctrl+C.
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	r, err = runWith(ctx, t, db, "snomed", next, source.Options{Complete: true}, nil)
	if !errors.Is(err, ErrStopped) || value[string](t, db, "SELECT state FROM load WHERE id = $1", r.Load) != "stopped" || leftovers(t, db, r.Load) != 0 {
		t.Errorf("not stopped cleanly: %v", err)
	}

	// Also in the first moments, when a table can be on its way.
	var loads []int32
	for i := range 60 {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Duration(i)*time.Millisecond/2, cancel)
		r, err := runWith(ctx, t, db, "snomed", next, source.Options{Complete: true}, nil)
		if err == nil {
			t.Error("not stopped")
		}
		loads = append(loads, r.Load)
	}
	time.Sleep(200 * time.Millisecond)
	for _, id := range loads {
		if n := leftovers(t, db, id); id != 0 && n != 0 {
			t.Errorf("load %d was stopped, but %d tables were left", id, n)
		}
	}

	// A crash leaves a running load whose lock nobody has. One that is alive is left alone.
	for _, sql := range []string{
		"INSERT INTO load (id, format, file, state, confirmed_by) VALUES (1000, 'csv', 'x', 'running', 'x'), (1001, 'csv', 'x', 'running', 'x')",
		"CREATE TABLE concept_l1000 (LIKE concept)", "CREATE TABLE concept_l1001 (LIKE concept)",
	} {
		if _, err := db.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	alive, err := db.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer alive.Release()
	if _, err := alive.Exec(t.Context(), "SELECT pg_advisory_lock($1, 1001)", database.LockLoad); err != nil {
		t.Fatal(err)
	}
	if err := Sweep(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if s := value[string](t, db, "SELECT string_agg(state, ' ' ORDER BY id) FROM load WHERE id >= 1000"); s != "interrupted running" {
		t.Errorf("after a crash: %s", s)
	}
	if leftovers(t, db, 1000) != 0 || leftovers(t, db, 1001) != 1 {
		t.Error("the wrong tables were removed")
	}
	// The old version was there all the time.
	if n := value[int](t, db, "SELECT count(*)::int FROM version v JOIN concept c USING (load_id) WHERE v.load_id = $1", old.Load); n != 207 {
		t.Errorf("the old version has %d codes", n)
	}
}

// A question that is being answered must not make a load or a removal fail, or the other way round.
func TestReadWhileLoading(t *testing.T) {
	t.Parallel()
	db, _ := testdb.New(t)
	if _, err := run(t, db, "snomed", release(t, sample.SNOMED{Concepts: 200, Date: "20260101"}), source.Options{Complete: true}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	failed := make(chan error, 1)
	var slowest time.Duration
	go func() {
		defer close(failed)
		for ctx.Err() == nil {
			start := time.Now()
			var n int
			err := db.QueryRow(context.Background(), "SELECT count(*)::int FROM version v JOIN concept c ON c.load_id = v.load_id AND c.version_id = v.id WHERE v.version LIKE '%20260101' AND c.code = $1", sample.ID(5, "10")).Scan(&n)
			if err != nil || n != 1 {
				failed <- fmt.Errorf("%d, %v", n, err)
				return
			}
			slowest = max(slowest, time.Since(start))
		}
	}()
	dir := release(t, sample.SNOMED{Concepts: 2000, Date: "20260701"})
	for range 3 {
		r, err := run(t, db, "snomed", dir, source.Options{Complete: true})
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := Remove(t.Context(), db, r.Load); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	cancel()
	if err := <-failed; err != nil {
		t.Fatal(err)
	}
	if slowest > 2*time.Second {
		t.Errorf("a question took %s", slowest)
	}
}

func TestEditions(t *testing.T) {
	t.Parallel()
	const head = "id\teffectiveTime\tactive\tmoduleId\trefsetId\treferencedComponentId\tsourceEffectiveTime\ttargetEffectiveTime\n"
	row := func(module, needs, date string) string {
		return "x\t20260101\t1\t" + module + "\t900000000000534007\t" + needs + "\t" + date + "\t20260101\n"
	}
	const core, model, maps, national, other = "900000000000207008", "900000000000012004", "449080006", "99999991000109", "99999992000109"
	international := row(core, model, "20260101") + row(maps, core, "20260101")
	for want, rows := range map[string]string{
		core + "/version/20260101":     international,
		national + "/version/20260315": international + row(national, core, "20260315") + row(national, model, "20260315"),
		"":                             international + row(national, core, "20260315") + row(other, core, "20260315"),
	} {
		db, _ := testdb.New(t)
		dir := release(t, sample.SNOMED{Concepts: 100, Date: "20260101"})
		found, _ := filepath.Glob(filepath.Join(dir, "Snapshot/Refset/Metadata/*ModuleDependency*"))
		if err := os.WriteFile(found[0], []byte(head+rows), 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := run(t, db, "snomed", dir, source.Options{Complete: true})
		switch {
		case want == "" && (err == nil || !strings.Contains(err.Error(), "-version")):
			t.Errorf("two editions: %v", err)
		case want != "" && (err != nil || !slices.Equal(r.Versions, []Version{{sct, sct + "/" + want, 107}})):
			t.Errorf("%s: %v %v", want, r.Versions, err)
		}
	}
}
