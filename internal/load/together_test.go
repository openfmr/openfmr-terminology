package load

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openfmr/openfmr-terminology/internal/archive"
	"github.com/openfmr/openfmr-terminology/internal/sample"
	"github.com/openfmr/openfmr-terminology/internal/source"
	"github.com/openfmr/openfmr-terminology/internal/testdb"
)

func extension(t *testing.T, base string, e sample.Extension) string {
	t.Helper()
	dir := t.TempDir()
	if err := e.Write(base, dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func opened(t *testing.T, names ...string) (list []*archive.Set) {
	t.Helper()
	for _, name := range names {
		s, err := archive.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		list = append(list, s)
	}
	return
}

// merge is the slow and simple way: one file instead of two, with the newest row of each id.
func merge(t *testing.T, base, more string) string {
	t.Helper()
	dir := t.TempDir()
	err := filepath.Walk(base, func(name string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rows, order := map[string][]string{}, []string{}
		head := ""
		for _, from := range []string{base, more} {
			b, err := os.ReadFile(filepath.Join(from, strings.TrimPrefix(name, base)))
			if err != nil {
				return err
			}
			for i, l := range strings.Split(strings.TrimSpace(string(b)), "\r\n") {
				if i == 0 {
					head = l
					continue
				}
				cols := strings.Split(l, "\t")
				old, there := rows[cols[0]]
				if !there {
					order = append(order, cols[0])
				}
				if !there || cols[1] >= old[1] {
					rows[cols[0]] = cols
				}
			}
		}
		for _, id := range order {
			head += "\r\n" + strings.Join(rows[id], "\t")
		}
		to := filepath.Join(dir, strings.TrimPrefix(name, base))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		return os.WriteFile(to, []byte(head+"\r\n"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestExtension(t *testing.T) {
	t.Parallel()
	db, _ := testdb.New(t)
	base := release(t, sample.SNOMED{Concepts: 3000, Date: "20260101", Maps: true, Rules: true})
	more := extension(t, base, sample.Extension{Date: "20260301", Needs: "20260101"})
	version := sct + "/" + sample.Module + "/version/20260301"
	other, _ := testdb.New(t) // the same version can't be loaded twice
	slow, err := run(t, other, "snomed", merge(t, base, more), source.Options{Complete: true})
	if err != nil {
		t.Fatal(err)
	}
	fast, err := run(t, db, "snomed", more, source.Options{Complete: true, With: opened(t, base)})
	if err != nil {
		t.Fatal(err)
	}
	if v := fast.Versions[0]; v != slow.Versions[0] || v.Version != version || v.Concepts < 3030 || fast.Pairs != slow.Pairs {
		t.Errorf("%+v, not %+v", fast, slow)
	}
	for what, sql := range map[string]string{
		"concepts":      "SELECT code || '|' || display || '|' || inactive FROM concept WHERE load_id = $1",
		"names":         "SELECT c.code || '|' || n::text FROM (SELECT concept, language, kind, value, (SELECT array_agg(x ORDER BY x) FROM unnest(preferred) x) p, (SELECT array_agg(x ORDER BY x) FROM unnest(acceptable) x) a FROM name WHERE load_id = $1) m JOIN concept c ON c.load_id = $1 AND c.id = m.concept CROSS JOIN LATERAL (SELECT m.language, m.kind, m.value, m.p, m.a) n",
		"properties":    "SELECT c.code || '|' || p.code || '|' || p.value FROM property p JOIN concept c ON c.load_id = $1 AND c.id = p.concept WHERE p.load_id = $1",
		"relationships": "SELECT a.code || '|' || b.code || '|' || coalesce(c.code, '') || '|' || coalesce(r.value, '') || '|' || r.grp FROM relation r JOIN concept a ON a.load_id = $1 AND a.id = r.source JOIN concept b ON b.load_id = $1 AND b.id = r.type LEFT JOIN concept c ON c.load_id = $1 AND c.id = r.target WHERE r.load_id = $1",
		"members":       "SELECT a.code || '|' || b.code FROM member m JOIN concept a ON a.load_id = $1 AND a.id = m.refset JOIN concept b ON b.load_id = $1 AND b.id = m.concept WHERE m.load_id = $1",
		"what is above": "SELECT a.code || '|' || b.code FROM above m JOIN concept a ON a.load_id = $1 AND a.id = m.ancestor JOIN concept b ON b.load_id = $1 AND b.id = m.concept WHERE m.load_id = $1",
		"maps":          "SELECT m.url || '|' || m.version || '|' || x.code || '|' || coalesce(x.target, '') || '|' || x.equivalence FROM mapping x JOIN concept_map m ON m.load_id = $1 AND m.id = x.map WHERE x.load_id = $1",
		"rules":         "SELECT rules::text FROM version WHERE load_id = $1",
	} {
		sql = "SELECT coalesce(string_agg(x, E'\\n' ORDER BY x COLLATE \"C\"), '') FROM (" + sql + ") y (x)"
		a, b := value[string](t, db, sql, fast.Load), value[string](t, other, sql, slow.Load)
		if a != b || len(a) < 100 {
			t.Errorf("%s: %d and %d characters, and not the same", what, len(a), len(b))
		}
	}
	// What the made-up extension changed is there, and what is older than the release is not.
	changed := "SELECT count(*)::int FROM property WHERE load_id = $1 AND code = 'effectiveTime' AND value = $2"
	if n := value[int](t, db, changed, fast.Load, "20260301"); n < 100 {
		t.Errorf("%d concepts are from the extension", n)
	}
	if n := value[int](t, db, changed, fast.Load, "20200131"); n != 0 {
		t.Errorf("%d old rows count", n)
	}
}

// Releases that were not made for each other can't be loaded together.
func TestExtensionsThatDontFit(t *testing.T) {
	t.Parallel()
	db, _ := testdb.New(t)
	base := release(t, sample.SNOMED{Concepts: 200, Date: "20260101"})
	later := release(t, sample.SNOMED{Concepts: 200, Date: "20260701"})
	more := extension(t, base, sample.Extension{Date: "20260301", Needs: "20260101"})
	edit := func(dir, part, a, b string) string {
		dir2 := t.TempDir()
		if err := os.CopyFS(dir2, os.DirFS(dir)); err != nil {
			t.Fatal(err)
		}
		found, _ := filepath.Glob(dir2 + "/Snapshot/*/*" + part + "*")
		deep, _ := filepath.Glob(dir2 + "/Snapshot/*/*/*" + part + "*")
		done := false
		for _, f := range append(found, deep...) {
			b0, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			after := strings.ReplaceAll(string(b0), a, b)
			done = done || after != string(b0)
			_ = os.WriteFile(f, []byte(after), 0o600)
		}
		if !done {
			t.Fatalf("%s was not changed", part)
		}
		return dir2
	}
	third := sample.ID(71_000_000, "10")
	// Its own module builds on a second one, and only that one on the release.
	row := sample.Module + "\t900000000000534007\t"
	chain := edit(edit(more, "ModuleDependency", row+"900000000000012004\t20260301\t20260101", row+third+"\t20260301\t20260301"),
		"ModuleDependency", row+"900000000000207008", third+"\t900000000000534007\t900000000000207008")
	for what, x := range map[string]struct {
		dir  string
		with []string
		says string
	}{
		"without the release":     {more, nil, "-with"},
		"a later release":         {more, []string{later}, "don't fit together"},
		"a later one, in steps":   {chain, []string{later}, "don't fit together"},
		"the wrong way around":    {base, []string{more}, "does not build on"},
		"two of the same":         {more, []string{base, base}, "twice"},
		"two versions":            {more, []string{base, later}, "twice"},
		"a third one is missing":  {edit(more, "ModuleDependency", "900000000000012004", third), []string{base}, "which is missing"},
		"it doesn't say":          {edit(more, "ModuleDependency", "\t1\t", "\t0\t"), []string{base}, "don't say which edition"},
		"the other doesn't say":   {more, []string{edit(base, "ModuleDependency", "\t1\t", "\t0\t")}, "don't say which one"},
		"a date that is no date":  {edit(more, "sct2_Concept", "\t20260301\t", "\tsoon\t"), []string{base}, "date is not valid"},
		"something else entirely": {more, []string{small(t)}, "no file sct2_Concept_Snapshot"},
	} {
		r, err := run(t, db, "snomed", x.dir, source.Options{Complete: true, With: opened(t, x.with...)})
		if err == nil || !strings.Contains(err.Error(), x.says) {
			t.Errorf("%s: %v", what, err)
		}
		if n := leftovers(t, db, r.Load); n != 0 {
			t.Errorf("%s: %d tables are left", what, n)
		}
	}
	old := "20260301\t1\t" + sample.Module + "\t900000000000534007\t900000000000012004"
	for what, dir := range map[string]string{"as it is": more, "in steps": chain,
		"with something it no longer needs": edit(more, "ModuleDependency", old, strings.Replace(strings.Replace(old, "\t1\t", "\t0\t", 1), "900000000000012004", third, 1))} {
		r, err := run(t, db, "snomed", dir, source.Options{Complete: true, With: opened(t, base)})
		if err != nil {
			t.Errorf("%s: %v", what, err)
			continue
		}
		if _, err := Remove(t.Context(), db, r.Load); err != nil {
			t.Fatal(err)
		}
	}
}
