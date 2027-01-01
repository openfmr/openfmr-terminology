package server

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/openfmr/openfmr-terminology/internal/answer"
	"github.com/openfmr/openfmr-terminology/internal/database"
	"github.com/openfmr/openfmr-terminology/internal/load"
	"github.com/openfmr/openfmr-terminology/internal/sample"
	"github.com/openfmr/openfmr-terminology/internal/store"
	"github.com/openfmr/openfmr-terminology/internal/testdb"
)

// close asks $closure. The pairs are name and value, and for concept the value is SYSTEM|CODE or
// SYSTEM|CODE|VERSION. It returns the status, or the version and the lines, such as "low<high".
func (w *world) close(pairs ...string) (string, []string) {
	w.t.Helper()
	var list []object
	for i := 0; i < len(pairs); i += 2 {
		switch name, v := pairs[i], pairs[i+1]; name {
		case "concept":
			s := append(strings.Split(v, "|"), "")
			c := object{"system": s[0], "code": s[1]}
			if s[2] != "" {
				c["version"] = s[2]
			}
			list = append(list, object{"name": name, "valueCoding": c})
		case "reset", "dispose":
			list = append(list, object{"name": name, "valueBoolean": v == "true"})
		case "tx-resource":
			list = append(list, object{"name": name, "resource": json.RawMessage(v)})
		default:
			list = append(list, object{"name": name, "valueString": v})
		}
	}
	b, err := json.Marshal(parameters(list...))
	if err != nil {
		w.t.Fatal(err)
	}
	status, o := w.post("$closure", string(b))
	if status != 200 {
		return short(status, o), nil
	}
	if o["resourceType"] != "ConceptMap" || o["status"] != "active" {
		w.t.Errorf("%v", o)
	}
	var lines []string
	groups, _ := o["group"].([]any)
	for _, g := range groups {
		g := g.(map[string]any)
		if g["source"] != g["target"] {
			w.t.Errorf("%v", g)
		}
		for _, e := range g["element"].([]any) {
			e := e.(map[string]any)
			for _, x := range e["target"].([]any) {
				x := x.(map[string]any)
				if x["equivalence"] != "subsumes" {
					w.t.Errorf("%v", x)
				}
				lines = append(lines, fmt.Sprint(e["code"], "<", x["code"]))
			}
		}
	}
	return fmt.Sprint(o["version"]), lines
}

func TestClosure(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	w.files(`{"resourceType":"CodeSystem","url":"http://example.org/tree","version":"1","status":"active","content":"complete","caseSensitive":true,"hierarchyMeaning":"is-a","concept":[
			{"code":"one"},{"code":"two","concept":[{"code":"two-a","concept":[{"code":"two-a-1"},{"code":"two-a-2"}]},{"code":"two-b"}]}]}`,
		`{"resourceType":"CodeSystem","url":"http://example.org/parts","version":"1","status":"active","content":"complete","caseSensitive":true,"hierarchyMeaning":"part-of","concept":[{"code":"one"}]}`,
		`{"resourceType":"CodeSystem","url":"http://example.org/part","version":"1","status":"active","content":"fragment","caseSensitive":true,"hierarchyMeaning":"is-a","concept":[{"code":"one"}]}`,
		`{"resourceType":"CodeSystem","url":"http://example.org/any-case","version":"1","status":"active","content":"complete","caseSensitive":false,"hierarchyMeaning":"is-a","concept":[{"code":"One"}]}`)
	const tree = "http://example.org/tree|"
	step := func(want string, lines string, pairs ...string) {
		t.Helper()
		got, list := w.close(pairs...)
		if got != want || strings.Join(list, " ") != lines {
			t.Errorf("%v: %s %v, not %s %s", pairs, got, list, want, lines)
		}
	}
	name := func(pairs ...string) []string { return append([]string{"name", "my table"}, pairs...) }

	// The same steps as in the HL7 terminology tests.
	step("404 not-found", "", name("concept", tree+"two")...)
	step("404 not-found", "", name("version", "0")...)
	step("0", "", name()...)
	step("1", "", name("concept", tree+"two-a")...)
	step("2", "two-a-1<two-a", name("concept", tree+"two-a-1")...)
	step("3", "two-a<two two-a-1<two", name("concept", tree+"two")...)
	step("4", "", name("concept", tree+"one")...)
	step("5", "two-a-2<two two-a-2<two-a", name("concept", tree+"two-a-2")...)
	step("5", "", name("concept", tree+"two-a-1")...)
	step("6", "two-b<two", name("concept", tree+"two-b")...)
	step("6", "two-a<two two-a-1<two two-a-2<two two-a-2<two-a two-b<two", name("version", "2")...)
	step("6", "two-a<two two-a-1<two two-a-1<two-a two-a-2<two two-a-2<two-a two-b<two", name("version", "0")...)
	step("6", "", name("version", "6")...)
	step("422 conflict", "", name("version", "7")...)
	step("400 invalid", "", name("version", "x")...)

	// Nothing is added if one code can't be.
	other := func(what ...string) []string { return append([]string{"name", "other", "reset", "true"}, what...) }
	step("422 code-invalid", "", name("concept", tree+"one", "concept", tree+"three")...)
	step("422 incomplete", "", other("concept", tree+"two", "concept", "http://example.org/none|x")...)
	step("404 not-found", "", "name", "other", "version", "0")
	step("422 not-supported", "", other("concept", "http://example.org/parts|one")...)
	step("422 incomplete", "", other("concept", "http://example.org/part|one")...)
	step("400 invalid", "", other("concept", "http://example.org/any-case|ONE")...)
	step("1", "", other("concept", "http://example.org/any-case|One")...)
	step("400 invalid", "", other("concept", "|one")...)
	step("422 not-supported", "", other("tx-resource", `{"resourceType":"CodeSystem","url":"http://example.org/x","status":"active","content":"complete","concept":[{"code":"x"}]}`)...)
	step("400 invalid", "")
	step("400 invalid", "", "name", "a\nb")
	step("400 invalid", "", "name", strings.Repeat("x", 201))
	step("400 invalid", "", name("version", "0", "concept", tree+"one")...)
	step("400 invalid", "", name("version", "0", "reset", "true")...)
	step("400 invalid", "", name("dispose", "true", "reset", "true")...)
	step("422 not-supported", "", name("something", "else")...)
	step("422 not-supported", "", name("system-version", tree+"1")...)
	step("6", "", name("concept", tree+"one")...) // all of this changed nothing

	// A new version can have other answers, so the table has to be made again.
	w.files(`{"resourceType":"CodeSystem","url":"http://example.org/tree","version":"2","status":"active","content":"complete","caseSensitive":true,"hierarchyMeaning":"is-a","concept":[{"code":"one","concept":[{"code":"two"}]}]}`)
	step("422 conflict", "", name("concept", tree+"one")...)
	step("422 conflict", "", name("version", "0")...)
	step("1", "two<one", name("reset", "true", "concept", tree+"one", "concept", tree+"two")...)
	step("422 conflict", "", name("concept", tree+"two-b|1")...)
	step("1", "two-b<two", name("reset", "true", "concept", tree+"two|1", "concept", tree+"two-b|1")...)
	step("1", "two-b<two", name("version", "0")...)
	step("0", "", name("dispose", "true")...)
	step("404 not-found", "", name("version", "0")...)
	var left int
	if err := w.db.QueryRow(t.Context(), "SELECT (SELECT count(*) FROM closure_code WHERE closure = 'my table') + (SELECT count(*) FROM closure_system WHERE closure = 'my table')").Scan(&left); err != nil || left != 0 {
		t.Errorf("%d rows are left, %v", left, err)
	}
	if _, o := w.get("metadata"); !strings.Contains(fmt.Sprint(o["rest"]), "ConceptMap-closure") {
		t.Error("the list of operations doesn't name it")
	}
	if logs := w.logs.String(); strings.Contains(logs, "two-a") || strings.Contains(logs, "my table") {
		t.Error("a code or the name of a table is in the logs")
	}
	if status, _ := w.get("$closure", "name", "my table"); status != 404 {
		t.Errorf("GET may not change anything, but it is %d", status)
	}
}

// Whatever order codes come in, and who sends them, the lines together are all there are.
func TestClosureRandom(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	id := w.snomed(sample.SNOMED{Concepts: 300, Date: "20260101", Circle: true, Maps: true, Rules: true}).Load
	r := rand.New(rand.NewPCG(5, 6))
	all := map[string]bool{}
	rows, err := w.db.Query(t.Context(), `SELECT l.code || '<' || h.code FROM above a JOIN concept l ON l.load_id = $1 AND l.id = a.concept JOIN concept h ON h.load_id = $1 AND h.id = a.ancestor WHERE a.load_id = $1 AND l.id <> h.id`, id)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		all[s] = true
	}
	in := map[string]bool{}
	var mu sync.Mutex
	table := map[string]bool{} // what the callers have together
	came := map[int][]string{} // and with which version
	if got, _ := w.close("name", "random"); got != "0" {
		t.Fatal(got)
	}
	expected := func() []string {
		want := map[string]bool{}
		for s := range all {
			if low, high, _ := strings.Cut(s, "<"); in[low] && in[high] {
				want[s] = true
			}
		}
		return slices.Sorted(maps.Keys(want))
	}
	var batches [][]string
	for range 40 {
		var one []string
		for range 1 + r.IntN(8) {
			c := sample.ID(r.IntN(300), "10")
			if r.IntN(4) == 0 {
				c = sample.ID(r.IntN(20), "10")
			}
			in[c] = true
			one = append(one, "concept", sct+"|"+c)
		}
		batches = append(batches, one)
	}
	// Four callers at the same time.
	var wait sync.WaitGroup
	work := make(chan []string)
	for range 4 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for b := range work {
				got, lines := w.close(append([]string{"name", "random"}, b...)...)
				mu.Lock()
				if strings.Contains(got, " ") {
					t.Errorf("%s", got)
				}
				if version, err := strconv.Atoi(got); err == nil && lines != nil {
					came[version] = lines
				}
				for _, l := range lines {
					if table[l] {
						t.Errorf("%s came twice", l)
					}
					table[l] = true
				}
				mu.Unlock()
			}
		}()
	}
	for _, b := range batches {
		work <- b
	}
	close(work)
	wait.Wait()
	want := expected()
	if got := slices.Sorted(maps.Keys(table)); !slices.Equal(got, want) || len(want) < 100 {
		t.Errorf("%d lines, not %d", len(got), len(want))
	}
	now, lines := w.close("name", "random", "version", "0")
	slices.Sort(lines)
	if !slices.Equal(lines, want) {
		t.Errorf("from the start: %d lines, not %d", len(lines), len(want))
	}
	// Since each version, exactly the lines that came after it.
	last, err := strconv.Atoi(now)
	if err != nil || last < 20 {
		t.Fatal(now)
	}
	for since := range last + 1 {
		want := map[string]bool{}
		for version, lines := range came {
			for _, l := range lines {
				if version > since {
					want[l] = true
				}
			}
		}
		got, lines := w.close("name", "random", "version", fmt.Sprint(since))
		slices.Sort(lines)
		if got != now || !slices.Equal(lines, slices.Sorted(maps.Keys(want))) {
			t.Errorf("since %d: %s, %d lines, not %d", since, got, len(lines), len(want))
		}
	}
	// Codes that need several ones to be made, and a release that went away.
	if got, _ := w.close("name", "random", "concept", sct+"|"+sample.ID(20, "10")+"+"+sample.ID(0, "10")); got != "422 not-supported" {
		t.Error(got)
	}
	if _, err := load.Remove(t.Context(), w.db, id); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.close("name", "random", "version", "0"); got != "422 conflict" {
		t.Error(got)
	}
}

func TestClosureLimits(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	w.files(`{"resourceType":"CodeSystem","url":"http://example.org/tree","version":"1","status":"active","content":"complete","caseSensitive":true,"concept":[{"code":"one"}]}`)
	const one = "http://example.org/tree|one"
	many := []string{"name", "x", "reset", "true"}
	for range answer.MaxClosure {
		many = append(many, "concept", one)
	}
	if got, _ := w.close(many...); got != "1" {
		t.Error(got)
	}
	if got, _ := w.close(append(many, "concept", one)...); got != "422 too-costly" {
		t.Error(got)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := w.db.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	w.close("name", "x")
	exec("UPDATE closure SET codes = $1", answer.MaxCodes)
	if got, _ := w.close("name", "x", "concept", one); got != "422 too-costly" {
		t.Error(got)
	}
	exec("UPDATE closure SET codes = codes - 1")
	if got, _ := w.close("name", "x", "concept", one); got != "1" {
		t.Error(got)
	}
	exec("INSERT INTO closure (name) SELECT 't' || n FROM generate_series(2, $1::int) n", answer.MaxClosures)
	if got, _ := w.close("name", "another"); got != "422 too-costly" {
		t.Error(got)
	}
	if got, _ := w.close("name", "x"); got != "0" { // one that is there can always be started again
		t.Error(got)
	}
	if ok, err := store.ForgetClosure(t.Context(), w.db, "t2"); err != nil || !ok {
		t.Error(ok, err)
	}
	if ok, err := store.ForgetClosure(t.Context(), w.db, "t2"); err != nil || ok {
		t.Error(ok, err)
	}
	if list, err := store.Closures(t.Context(), w.db); err != nil || len(list) != answer.MaxClosures-1 {
		t.Error(len(list), err)
	}
	if got, _ := w.close("name", "another"); got != "0" {
		t.Error(got)
	}
}

// An answer that had only some of the lines would say "no" about the others.
func TestClosureLines(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	w.others()
	if got, _ := w.close("name", "x", "reset", "true", "concept", mms+"|Chapter-99"); got != "422 not-supported" {
		t.Errorf("a place that has no code of its own: %s", got)
	}
	// Each of 700 codes is under all before it, which makes 244,650 lines.
	var codes, pairs []string
	for i := range 700 {
		codes = append(codes, fmt.Sprintf(`{"code":"c%d","property":[{"code":"parent","valueCode":"c%d"}]}`, i, max(0, i-1)))
		pairs = append(pairs, "concept", fmt.Sprintf("http://example.org/chain|c%d", i))
	}
	codes[0] = `{"code":"c0"}`
	w.files(`{"resourceType":"CodeSystem","url":"http://example.org/chain","version":"1","status":"active","content":"complete","caseSensitive":true,"hierarchyMeaning":"is-a","property":[{"code":"parent","uri":"http://hl7.org/fhir/concept-properties#parent","type":"code"}],"concept":[` + strings.Join(codes, ",") + `]}`)
	w.close("name", "chain")
	if got, _ := w.close(append([]string{"name", "chain"}, pairs...)...); got != "422 too-costly" {
		t.Errorf("all at once: %s", got)
	}
	got, lines := w.close(append([]string{"name", "chain"}, pairs[:1200]...)...)
	if got != "1" || len(lines) != 600*599/2 {
		t.Errorf("the first 600: %s, %d lines", got, len(lines))
	}
	got, more := w.close(append([]string{"name", "chain"}, pairs[1200:]...)...)
	if got != "2" || len(lines)+len(more) != 700*699/2 {
		t.Errorf("the other 100: %s, %d lines", got, len(more))
	}
	if got, _ := w.close("name", "chain", "version", "0"); got != "422 too-costly" {
		t.Errorf("everything again: %s", got)
	}
}

// Without the option, the server can't change anything.
func TestNoClosure(t *testing.T) {
	t.Parallel()
	_, address := testdb.New(t)
	read, err := database.OpenToRead(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(read.Close)
	s := httptest.NewServer((&Server{DB: read, Log: slog.New(slog.DiscardHandler)}).Handler())
	t.Cleanup(s.Close)
	w := &world{t, nil, s.URL + "/fhir/", nil}
	if got, _ := w.close("name", "x"); got != "422 not-supported" {
		t.Error(got)
	}
	if _, err := read.Exec(t.Context(), "INSERT INTO closure (name) VALUES ('x')"); err == nil {
		t.Error("the connection for reading can write")
	}
	r, err := http.Get(s.URL + "/fhir/metadata")
	if status, o := w.read(r, err); status != 200 || strings.Contains(fmt.Sprint(o), "closure") {
		t.Errorf("%d %v", status, o)
	}
}
