package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr-terminology/internal/archive"
	"github.com/openfmr/openfmr-terminology/internal/database"
	"github.com/openfmr/openfmr-terminology/internal/fhirxml"
	"github.com/openfmr/openfmr-terminology/internal/load"
	"github.com/openfmr/openfmr-terminology/internal/sample"
	"github.com/openfmr/openfmr-terminology/internal/source"
	"github.com/openfmr/openfmr-terminology/internal/store"
	"github.com/openfmr/openfmr-terminology/internal/testdb"
)

const (
	sct   = "http://snomed.info/sct"
	first = sct + "/900000000000207008/version/20260101"
	later = sct + "/900000000000207008/version/20260701"
	icd   = "http://example.org/icd"
	mms   = "http://id.who.int/icd/release/11/mms"
	color = "http://example.org/colours"
)

type world struct {
	t    *testing.T
	db   *pgxpool.Pool
	url  string
	logs *safeBuffer
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *safeBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func start(t *testing.T, token string) *world {
	t.Helper()
	db, address := testdb.New(t)
	read, err := database.OpenToRead(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(read.Close)
	logs := &safeBuffer{}
	change, err := database.OpenToChange(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(change.Close)
	s := httptest.NewServer((&Server{DB: read, Closures: change, Log: slog.New(slog.NewJSONHandler(logs, nil)), Token: token}).Handler())
	t.Cleanup(s.Close)
	return &world{t, db, s.URL + "/fhir/", logs}
}

func (w *world) load(format, name string, o source.Options) load.Result {
	w.t.Helper()
	set, err := archive.Open(name)
	if err != nil {
		w.t.Fatal(err)
	}
	defer set.Close()
	r, err := load.Run(w.t.Context(), w.db, set, load.Options{Format: format, File: "x", ConfirmedBy: "Made-up tester", Source: o})
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

func (w *world) snomed(s sample.SNOMED) load.Result {
	w.t.Helper()
	dir := w.t.TempDir()
	if err := s.Write(dir); err != nil {
		w.t.Fatal(err)
	}
	return w.load("snomed", dir, source.Options{Complete: true})
}

func (w *world) others() {
	w.t.Helper()
	dir := w.t.TempDir()
	if err := sample.Small(dir); err != nil {
		w.t.Fatal(err)
	}
	w.load("loinc", filepath.Join(dir, "loinc"), source.Options{Version: "9.99"})
	w.load("icd11", filepath.Join(dir, "icd11"), source.Options{})
	w.load("icd10", filepath.Join(dir, "icd10"), source.Options{URL: icd})
	w.load("csv", filepath.Join(dir, "csv", "codes.csv"), source.Options{URL: "http://example.org/animals", Version: "1", CSV: source.CSV{Code: "code", Display: "text", Parent: "up"}})
	w.load("fhir", filepath.Join(dir, "fhir"), source.Options{})
}

// sets loads value sets, given as JSON without the resourceType.
func (w *world) sets(list ...string) load.Result {
	w.t.Helper()
	dir := w.t.TempDir()
	for i, s := range list {
		_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", i)), []byte(`{"resourceType":"ValueSet","status":"active",`+s+`}`), 0o600)
	}
	return w.load("fhir", dir, source.Options{})
}

func (w *world) get(path string, pairs ...string) (int, map[string]any) {
	w.t.Helper()
	q := url.Values{}
	for i := 0; i < len(pairs); i += 2 {
		q.Add(pairs[i], pairs[i+1])
	}
	r, err := http.Get(w.url + path + "?" + q.Encode())
	return w.read(r, err)
}

func (w *world) post(path, body string) (int, map[string]any) {
	w.t.Helper()
	r, err := http.Post(w.url+path, "application/fhir+json", strings.NewReader(body))
	return w.read(r, err)
}

func (w *world) read(r *http.Response, err error) (int, map[string]any) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	var o map[string]any
	if err := json.Unmarshal(b, &o); err != nil {
		w.t.Fatalf("%d is not JSON: %s", r.StatusCode, b)
	}
	// Every answer can be written as XML, and then says the same.
	var again map[string]any
	if x, err := fhirxml.FromJSON(b); err != nil {
		w.t.Errorf("not possible as XML: %v: %.2000s", err, b)
	} else if x, err = fhirxml.ToJSON(x); err != nil || json.Unmarshal(x, &again) != nil || !reflect.DeepEqual(o, again) {
		w.t.Errorf("as XML it is different: %v\n%.2000s\n%.2000s", err, b, x)
	}
	return r.StatusCode, o
}

// short makes an answer short: yes, no, an outcome, or the status with the code of the issue.
func short(status int, o map[string]any) string {
	if status != 200 {
		i, _ := o["issue"].([]any)
		if o["resourceType"] != "OperationOutcome" || len(i) != 1 {
			return fmt.Sprint(status, " without an OperationOutcome")
		}
		return fmt.Sprint(status, " ", i[0].(map[string]any)["code"])
	}
	switch v := parameter(o, "result").(type) {
	case bool:
		return map[bool]string{true: "yes", false: "no"}[v]
	}
	return fmt.Sprint(parameter(o, "outcome"))
}

func parameter(o map[string]any, name string) any {
	list, _ := o["parameter"].([]any)
	for _, x := range list {
		if x := x.(map[string]any); x["name"] == name {
			for k, v := range x {
				if strings.HasPrefix(k, "value") {
					return v
				}
			}
		}
	}
	return nil
}

func (w *world) want(want, path string, pairs ...string) map[string]any {
	w.t.Helper()
	status, o := w.get(path, pairs...)
	if got := short(status, o); got != want {
		w.t.Errorf("%s %q: %s, not %s: %v", path, pairs, got, want, o)
	}
	return o
}

func codes(o map[string]any) []string {
	x, _ := o["expansion"].(map[string]any)
	list, _ := x["contains"].([]any)
	all := []string{}
	for _, c := range list {
		all = append(all, c.(map[string]any)["code"].(string))
	}
	return all
}

const codeSystemValidate, setValidate = "CodeSystem/$validate-code", "ValueSet/$validate-code"

func TestCodes(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	right := sample.ID(5, "10")
	w.want("404 not-found", codeSystemValidate, "url", sct, "code", right)
	w.snomed(sample.SNOMED{Concepts: 300, Date: "20260101", Circle: true})
	w.others()
	for _, x := range [][3]string{
		{"yes", sct, right},
		{"yes", sct, sample.ID(49, "10")}, // inactive, but it exists
		{"no", sct, "1234567890"},
		{"422 incomplete", sct, right + ":" + right + "=" + right}, // without the rules for these
		{"yes", sct, right + " |Made-up|"},
		{"no", sct, right + ":"}, {"no", sct, "abc"},
		{"yes", "http://loinc.org", "99901-1"},
		{"no", "http://loinc.org", "99901-2"},
		{"yes", "http://loinc.org", "lp999001-1"}, // LOINC ignores capital letters
		{"no", "http://loinc.org", "LP123-4"},     // the parts are loaded
		{"422 incomplete", "http://loinc.org", "LG123-4"},
		{"yes", mms, "ZZ10.0"},
		{"no", mms, "ZZ99"},
		{"422 not-supported", mms, "ZZ10&XN8P1"},
		{"422 not-supported", mms, "Chapter-99"},
		{"422 not-supported", mms, "BlockL1-ZZ1"},
		{"yes", icd, "Z98.0"},
		{"no", icd, "Z98.7"},
		{"422 incomplete", icd, "Z99.0"}, // a modifier makes this code
		{"422 incomplete", icd, "z98"},   // nobody says whether capital letters matter
		{"422 incomplete", "http://example.org/animals", "zebra"},
		{"yes", color, "red"},
		{"no", color, "RED"},
		{"422 incomplete", "http://example.org/parts", "door"},
		{"404 not-found", "http://example.org/none", "x"},
		{"400 invalid", sct, ""},
	} {
		w.want(x[0], codeSystemValidate, "url", x[1], "code", x[2])
	}
	if o := w.want("yes", codeSystemValidate, "url", sct, "code", sample.ID(49, "10")); parameter(o, "inactive") != true || parameter(o, "version") != first {
		t.Errorf("it does not say that the code is inactive: %v", o)
	}
	if o := w.want("yes", codeSystemValidate, "url", color, "code", "red", "display", " rojo"); parameter(o, "message") != nil || parameter(o, "display") != "Red" {
		t.Errorf("a name in another language: %v", o)
	}
	if o := w.want("yes", codeSystemValidate, "url", color, "code", "red", "display", "Green"); parameter(o, "message") == nil {
		t.Errorf("a wrong name is not mentioned: %v", o)
	}
	w.want("yes", codeSystemValidate, "url", color, "code", "colour")
	w.want("no", codeSystemValidate, "url", color, "code", "colour", "abstract", "false")

	// What is not understood is refused, not ignored.
	w.want("422 not-supported", codeSystemValidate, "url", color, "code", "red", "date", "2020-01-01")
	w.want("400 invalid", codeSystemValidate, "url", color, "code", "red", "code", "blue")
	w.want("404 not-found", codeSystemValidate, "url", color, "code", "red", "version", "2")
	w.want("406 not-supported", codeSystemValidate, "url", color, "code", "red", "_format", "ttl")

	concept := `{"resourceType":"Parameters","parameter":[{"name":"codeableConcept","valueCodeableConcept":{"coding":[%s]}}]}`
	c := func(system, code string) string { return fmt.Sprintf(`{"system":%q,"code":%q}`, system, code) }
	for body, want := range map[string]string{
		`{"resourceType":"Parameters","parameter":[{"name":"url","valueUri":"` + color + `"},{"name":"code","valueCode":"red"}]}`:                  "yes",
		`{"resourceType":"Parameters","parameter":[{"name":"coding","valueCoding":` + c(color, "pink") + `}]}`:                                     "no",
		fmt.Sprintf(concept, c(color, "pink")+","+c(sct, right)):                                                                                   "yes",
		fmt.Sprintf(concept, c(color, "pink")+","+c("http://example.org/none", "1")):                                                               "404 not-found",
		`{"resourceType":"Parameters","parameter":[{"name":"url","valueUri":"x"},{"name":"codeSystem","resource":{"resourceType":"CodeSystem"}}]}`: "422 not-supported",
		`{"resourceType":"Patient"}`: "400 invalid",
		`{`:                          "400 invalid",
		`{"x":"` + strings.Repeat("x", maxBody) + `"}`: "422 too-long",
	} {
		if got := short(w.post(codeSystemValidate, body)); got != want {
			t.Errorf("%.300s: %s, not %s", body, got, want)
		}
	}
}

func TestSubsumes(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	w.snomed(sample.SNOMED{Concepts: 300, Date: "20260101", Circle: true})
	w.others()
	for _, x := range [][4]string{
		{"subsumes", mms, "ZZ10", "ZZ10.0"},
		{"subsumed-by", mms, "ZZ10.0", "ZZ10"},
		{"not-subsumed", mms, "ZZ11", "ZZ10.0"},
		{"equivalent", mms, "ZZ11", "ZZ11"},
		{"subsumes", icd, "XX", "Z98.0"},
		{"equivalent", sct, sample.ID(1, "10"), sample.ID(3, "10")}, // in a circle
		{"subsumes", sct, "138875005", sample.ID(200, "10")},
		{"404 not-found", mms, "ZZ10", "ZZ99"},
		{"422 incomplete", icd, "Z98", "Z99.0"},
		{"422 not-supported", "http://example.org/parts", "car", "wheel"}, // part-of is not is-a
		{"subsumes", "http://example.org/animals", "A", "B"},
		{"422 incomplete", "http://example.org/animals", "B", "C"},
	} {
		w.want(x[0], "CodeSystem/$subsumes", "system", x[1], "codeA", x[2], "codeB", x[3])
	}
}

// TestPart loads only a part of SNOMED CT. It may never say "no" or list codes as if they were all.
func TestPart(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	dir := t.TempDir()
	if err := (sample.SNOMED{Concepts: 100, Date: "20260101", Maps: true}).Write(dir); err != nil {
		t.Fatal(err)
	}
	if r := w.load("snomed", dir, source.Options{}); !strings.Contains(fmt.Sprint(r.Notes), "a part of SNOMED CT") {
		t.Errorf("taken to be complete: %v", r)
	}
	id := func(n int) string { return sample.ID(n, "10") }
	yes := 0
	for n := range 130 { // from 100 on, they are not there
		for _, x := range [][]string{
			{codeSystemValidate, "url", sct, "code", id(n)},
			{setValidate, "url", sct + "?fhir_vs=isa/" + id(5), "system", sct, "code", id(n)},
			{setValidate, "url", sct + "?fhir_vs", "system", sct, "code", id(n)},
			{setValidate, "url", sct + "?fhir_vs=ecl/%2A%20MINUS%20%3C%3C" + id(5), "system", sct, "code", id(n)},
			{"CodeSystem/$subsumes", "system", sct, "codeA", id(5), "codeB", id(n)},
		} {
			status, o := w.get(x[0], x[1:]...)
			switch text := fmt.Sprint(o); {
			case status == 200 && (strings.Contains(text, "valueBoolean:false") || strings.Contains(text, "not-subsumed")):
				t.Errorf("%q: %s", x, text)
			case status == 200:
				yes++
				if n >= 100 {
					t.Errorf("%q: %s", x, text)
				}
			case status != 422:
				t.Errorf("%q: %d %s", x, status, text)
			}
		}
	}
	if yes < 200 {
		t.Errorf("only %d answers were yes", yes)
	}
	w.want("422 incomplete", "ValueSet/$expand", "url", sct+"?fhir_vs", "count", "5")
	w.want("422 incomplete", "ValueSet/$expand", "url", sct+"?fhir_vs", "filter", "made", "count", "5")
}

func TestVersions(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	w.snomed(sample.SNOMED{Concepts: 300, Date: "20260101"})
	w.snomed(sample.SNOMED{Concepts: 300, Extra: 10, Date: "20260701"})
	newCode, ask := sample.ID(305, "10"), func(want string, more ...string) {
		t.Helper()
		w.want(want, codeSystemValidate, append([]string{"url", sct, "code", sample.ID(305, "10")}, more...)...)
	}
	ask("yes") // the newest answers
	ask("no", "version", first)
	ask("yes", "version", later)
	ask("yes", "version", sct+"/900000000000207008")
	ask("404 not-found", "version", sct+"/11000172109")
	choose := func(url, v string) {
		t.Helper()
		if err := store.SetDefault(t.Context(), w.db, url, v); err != nil {
			t.Fatal(err)
		}
	}
	choose(sct, first)
	ask("422 incomplete") // the chosen one does not have it, but another does
	w.want("no", codeSystemValidate, "url", sct, "code", "1234567890")
	choose(sct, sct+"/900000000000207008")
	ask("yes")
	choose(sct, "gone")
	ask("422 incomplete")
	if err := store.ForgetDefault(t.Context(), w.db, sct); err != nil {
		t.Fatal(err)
	}

	// Another edition: now someone has to choose.
	dir := t.TempDir()
	if err := (sample.SNOMED{Concepts: 100, Date: "20260301"}).Write(dir); err != nil {
		t.Fatal(err)
	}
	const national = sct + "/99999991000109"
	w.load("snomed", dir, source.Options{Complete: true, Version: national + "/version/20260301"})
	ask("422 incomplete")
	ask("yes", "version", later)
	choose(sct, sct+"/900000000000207008")
	ask("yes")
	w.want("yes", setValidate, "url", national+"?fhir_vs", "system", sct, "code", sample.ID(5, "10"))
	w.want("no", setValidate, "url", national+"?fhir_vs", "system", sct, "code", newCode)

	for _, v := range []string{"2.9", "2.10"} {
		f := filepath.Join(t.TempDir(), "x.csv")
		_ = os.WriteFile(f, []byte("c\nsame\nv"+v+"\n"), 0o600)
		w.load("csv", f, source.Options{URL: "http://example.org/v", Version: v, Complete: true, CSV: source.CSV{Code: "c"}})
	}
	if o := w.want("yes", codeSystemValidate, "url", "http://example.org/v", "code", "same"); parameter(o, "version") != "2.10" {
		t.Errorf("2.9 counts as newer than 2.10: %v", o)
	}
	w.want("422 incomplete", codeSystemValidate, "url", "http://example.org/v", "code", "v2.9")
}

func TestValueSets(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	w.snomed(sample.SNOMED{Concepts: 300, Date: "20260101"})
	w.others()
	set := func(name, compose string) string {
		return `"url":"http://example.org/` + name + `","compose":{` + compose + `}`
	}
	one := func(name, include string) string { return set(name, `"include":[`+include+`]`) }
	filter := func(system, property, op, value string) string {
		return fmt.Sprintf(`{"system":%q,"filter":[{"property":%q,"op":%q,"value":%q}]}`, system, property, op, value)
	}
	colors := `{"system":"` + color + `"}`
	w.sets(
		one("fever", filter(mms, "concept", "is-a", "ZZ10")),
		one("under", filter(mms, "concept", "descendent-of", "ZZ10")),
		one("listed", `{"system":"`+mms+`","concept":[{"code":"ZZ10"},{"code":"ZZ77"}]}`),
		one("nested", `{"valueSet":["http://example.org/fever"]}`),
		one("both", `{"valueSet":["http://example.org/fever","http://example.org/listed"]}`),
		set("except", `"include":[`+filter(mms, "concept", "is-a", "ZZ10")+`],"exclude":[{"valueSet":["http://example.org/listed"]}]`),
		one("long", filter(color, "wavelength", "=", "700")),
		one("short", filter(color, "wavelength", "exists", "false")),
		one("mixed", colors+","+filter(mms, "concept", "is-a", "ZZ10")),
		one("unknown-part", colors+`,{"system":"http://example.org/none"}`),
		one("strange", filter(color, "wavelength", "longer than", "1")),
		one("strange2", filter(color, "smell", "=", "1")),
		one("regex", filter(color, "code", "regex", "r.*")),
		one("gone", filter(mms, "concept", "is-a", "ZZ55")),
		one("circle1", `{"valueSet":["http://example.org/circle2"]}`),
		one("circle2", `{"valueSet":["http://example.org/circle1"]}`),
		one("part", filter("http://loinc.org", "COMPONENT", "=", "Madeupin")),
		one("partcode", filter("http://loinc.org", "COMPONENT", "=", "LP999001-1")),
		one("animals", filter("http://example.org/animals", "concept", "is-a", "A")),
		set("extended", `"include":[{"system":"`+color+`","modifierExtension":[{"url":"http://example.org/x","valueBoolean":true}]}]`),
		set("locked", `"lockedDate":"2020-01-01","include":[`+colors+`]`),
		`"url":"http://example.org/empty"`,
		`"url":"http://example.org/twice","version":"1","compose":{"include":[{"system":"`+color+`","concept":[{"code":"red"},{"code":"blue"}]}]}`,
		`"url":"http://example.org/twice","version":"2","compose":{"include":[{"system":"`+color+`","concept":[{"code":"red"}]}]}`,
	)
	for _, x := range [][4]string{
		{"yes", "fever", mms, "ZZ10"}, {"yes", "fever", mms, "ZZ10.0"}, {"no", "fever", mms, "ZZ11"}, {"no", "fever", mms, "ZZ99"},
		{"no", "fever", color, "red"}, {"422 not-supported", "fever", mms, "ZZ10&XN8P1"},
		{"no", "under", mms, "ZZ10"}, {"yes", "under", mms, "ZZ10.Z"},
		{"yes", "listed", mms, "ZZ10"}, {"no", "listed", mms, "ZZ11"}, {"422 incomplete", "listed", mms, "ZZ77"},
		{"yes", "nested", mms, "ZZ10.0"}, {"yes", "both", mms, "ZZ10"}, {"no", "both", mms, "ZZ10.0"},
		{"no", "except", mms, "ZZ10"}, {"yes", "except", mms, "ZZ10.0"},
		{"yes", "long", color, "red"}, {"no", "long", color, "blue"}, {"yes", "short", color, "blue"},
		{"yes", "mixed", color, "blue"}, {"yes", "mixed", mms, "ZZ10"}, {"no", "mixed", mms, "ZZ11"},
		{"yes", "unknown-part", color, "red"}, {"422 incomplete", "unknown-part", "http://example.org/none", "x"},
		{"422 not-supported", "strange", color, "red"}, {"422 not-supported", "strange2", color, "red"}, {"422 not-supported", "regex", color, "red"},
		{"422 incomplete", "gone", mms, "ZZ10"}, {"422 not-supported", "circle1", mms, "ZZ10"},
		{"yes", "part", "http://loinc.org", "99901-1"}, {"no", "part", "http://loinc.org", "99903-7"},
		{"422 not-supported", "partcode", "http://loinc.org", "99901-1"},
		{"422 incomplete", "animals", "http://example.org/animals", "B"},
		{"422 not-supported", "extended", color, "red"}, {"422 not-supported", "locked", color, "red"}, {"422 not-supported", "empty", color, "red"},
		{"yes", "twice", color, "red"}, {"422 incomplete", "twice", color, "blue"}, {"no", "twice", color, "colour"},
		{"404 not-found", "none", color, "red"},
	} {
		w.want(x[0], setValidate, "url", "http://example.org/"+x[1], "system", x[2], "code", x[3])
	}
	w.want("no", setValidate, "url", "http://example.org/twice|2", "system", color, "code", "blue")
	w.want("yes", setValidate, "url", "http://example.org/twice", "valueSetVersion", "1", "system", color, "code", "blue")
	w.want("400 invalid", setValidate, "url", "http://example.org/fever", "code", "ZZ10")
	w.want("404 not-found", setValidate, "url", "http://example.org/fever", "system", mms, "systemVersion", "1999", "code", "ZZ10")

	// The value sets that SNOMED CT and LOINC define by their address.
	refset, member := sample.ID(0, "10"), sample.ID(10, "10")
	for _, x := range [][3]string{
		{"yes", sct + "?fhir_vs", member}, {"yes", sct + "?fhir_vs=isa/138875005", member}, {"no", sct + "?fhir_vs=isa/" + sample.ID(299, "10"), member},
		{"no", sct + "?fhir_vs=isa/138875005", sample.ID(49, "10")}, // inactive codes are under nothing
		{"yes", sct + "?fhir_vs=refset/" + refset, sample.ID(20, "10")}, {"no", sct + "?fhir_vs=refset/" + refset, sample.ID(21, "10")},
		{"422 incomplete", sct + "?fhir_vs=refset/" + member, member}, {"yes", sct + "?fhir_vs=refset", refset},
		{"yes", sct + "?fhir_vs=ecl/%3C138875005", member}, {"404 not-found", sct + "?other", member},
		{"yes", first + "?fhir_vs", member}, {"422 incomplete", later + "?fhir_vs", member},
	} {
		w.want(x[0], setValidate, "url", x[1], "system", sct, "code", x[2])
	}
	w.want("yes", setValidate, "url", "http://loinc.org/vs/LL9991-1", "system", "http://loinc.org", "code", "LA99902-9")
	w.want("no", setValidate, "url", "http://loinc.org/vs/LL9991-1", "system", "http://loinc.org", "code", "99901-1")
	w.want("422 incomplete", setValidate, "url", "http://loinc.org/vs/LL9992-9", "system", "http://loinc.org", "code", "LA99902-9")

	expand := func(want string, pairs ...string) map[string]any {
		t.Helper()
		status, o := w.get("ValueSet/$expand", pairs...)
		got := fmt.Sprint(codes(o))
		if status != 200 {
			got = short(status, o)
		}
		if got != want {
			t.Errorf("$expand %q: %s, not %s: %v", pairs, got, want, o)
		}
		return o
	}
	expand("[ZZ10 ZZ10.0 ZZ10.Z]", "url", "http://example.org/fever")
	// Codes that only group others come last, because the engine takes the first one to test with.
	expand("[blue red ZZ10 ZZ10.0 ZZ10.Z colour]", "url", "http://example.org/mixed", "count", "10")
	o := expand("[ZZ10.0]", "url", "http://example.org/fever", "count", "1", "offset", "1")
	if x := o["expansion"].(map[string]any); x["total"] != 3.0 || x["offset"] != 1.0 {
		t.Errorf("total and offset: %v", x)
	}
	expand("[]", "url", "http://example.org/fever", "count", "0")
	expand("422 incomplete", "url", "http://example.org/unknown-part")
	expand("422 incomplete", "url", "http://example.org/animals")
	expand("422 not-supported", "url", "http://example.org/fever", "contextDirection", "incoming")
	expand("400 invalid", "url", "http://example.org/fever", "count", "-1")
	if o := expand("[LA99901-1 LA99902-9]", "url", "http://loinc.org/vs/LL9991-1"); o["expansion"].(map[string]any)["extension"] == nil {
		t.Error("it does not say that the files don't list all LOINC codes")
	}
}

// Random value sets: what $expand lists is what a slow and simple calculation finds, and $validate-code
// agrees about every code.
func TestExpandValidateAndSlowCalculationAgree(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	id := w.snomed(sample.SNOMED{Concepts: 120, Date: "20260101", Circle: true}).Load
	type facts struct {
		up       map[string][]string
		all      []string
		inactive map[string]bool
		member   map[string]bool
	}
	f := facts{map[string][]string{}, nil, map[string]bool{}, map[string]bool{}}
	each := func(sql string, fn func(a, b string)) {
		rows, err := w.db.Query(t.Context(), sql, id)
		if err != nil {
			t.Fatal(err)
		}
		var a, b string
		if _, err := pgx.ForEachRow(rows, []any{&a, &b}, func() error { fn(a, b); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	each("SELECT code, inactive::text FROM concept WHERE load_id = $1 ORDER BY code", func(a, b string) { f.all, f.inactive[a] = append(f.all, a), b == "true" })
	each("SELECT c.code, p.code FROM parent x JOIN concept c ON c.load_id = $1 AND c.id = x.child JOIN concept p ON p.load_id = $1 AND p.id = x.parent WHERE x.load_id = $1", func(a, b string) { f.up[a] = append(f.up[a], b) })
	each("SELECT c.code, '' FROM member m JOIN concept c ON c.load_id = $1 AND c.id = m.concept WHERE m.load_id = $1", func(a, _ string) { f.member[a] = true })
	var above func(code string, seen map[string]bool)
	above = func(code string, seen map[string]bool) {
		for _, p := range f.up[code] {
			if !seen[p] {
				seen[p] = true
				above(p, seen)
			}
		}
	}
	isA := func(code, of string) bool {
		seen := map[string]bool{}
		above(code, seen)
		return code == of || seen[of]
	}

	r := rand.New(rand.NewPCG(3, 4))
	pickOne := func() string { return f.all[r.IntN(len(f.all))] }
	type test func(string) bool
	var list []string
	var tests []test
	include := func() (string, test) {
		var filters []string
		var must []test
		for range 1 + r.IntN(2) {
			x := pickOne()
			ops := []struct {
				property, op, value string
				is                  test
			}{
				{"concept", "is-a", x, func(c string) bool { return isA(c, x) }},
				{"concept", "descendent-of", x, func(c string) bool { return c != x && isA(c, x) }},
				{"concept", "is-not-a", x, func(c string) bool { return !isA(c, x) }},
				{"concept", "generalizes", x, func(c string) bool { return isA(x, c) }},
				{"parent", "=", x, func(c string) bool { return c != x && slices.Contains(f.up[c], x) }},
				{"child", "=", x, func(c string) bool { return c != x && slices.Contains(f.up[x], c) }},
				{"concept", "in", sample.ID(0, "10"), func(c string) bool { return f.member[c] }},
				{"inactive", "=", "true", func(c string) bool { return f.inactive[c] }},
				{"sufficientlyDefined", "=", "false", func(string) bool { return true }},
			}
			o := ops[r.IntN(len(ops))]
			filters = append(filters, fmt.Sprintf(`{"property":%q,"op":%q,"value":%q}`, o.property, o.op, o.value))
			must = append(must, o.is)
		}
		return `{"system":"` + sct + `","filter":[` + strings.Join(filters, ",") + `]}`, func(c string) bool {
			return !slices.ContainsFunc(must, func(m test) bool { return !m(c) })
		}
	}
	for i := range 60 {
		var parts [2][]string
		var is [2][]test
		for k := range 2 {
			for range r.IntN(3) + 1 - k {
				s, fn := include()
				if len(tests) > 0 && r.IntN(4) == 0 {
					n := r.IntN(len(tests))
					s, fn = fmt.Sprintf(`{"valueSet":["http://example.org/r%d"]}`, n), tests[n]
				}
				parts[k], is[k] = append(parts[k], s), append(is[k], fn)
			}
		}
		compose := `"include":[` + strings.Join(parts[0], ",") + `]`
		if len(parts[1]) > 0 {
			compose += `,"exclude":[` + strings.Join(parts[1], ",") + `]`
		}
		list = append(list, fmt.Sprintf(`"url":"http://example.org/r%d","compose":{%s}`, i, compose))
		tests = append(tests, func(c string) bool {
			yes := func(l []test) bool { return slices.ContainsFunc(l, func(m test) bool { return m(c) }) }
			return yes(is[0]) && !yes(is[1])
		})
	}
	w.sets(list...)
	sizes := map[int]bool{}
	for i, is := range tests {
		address := fmt.Sprintf("http://example.org/r%d", i)
		status, o := w.get("ValueSet/$expand", "url", address)
		got := codes(o)
		slices.Sort(got)
		want := slices.DeleteFunc(slices.Clone(f.all), func(c string) bool { return !is(c) })
		if status != 200 || !slices.Equal(got, want) && len(got)+len(want) > 0 {
			t.Fatalf("%s\n%d %v\nnot %v", list[i], status, got, want)
		}
		sizes[len(got)] = true
		for range 15 {
			c := pickOne()
			w.want(map[bool]string{true: "yes", false: "no"}[is(c)], setValidate, "url", address, "system", sct, "code", c)
		}
	}
	if len(sizes) < 8 {
		t.Errorf("the value sets are too alike: %v", slices.Collect(maps.Keys(sizes)))
	}
}

// While versions come and go, a right code may be unknown for a moment, but never wrong.
func TestNeverWrongWhileLoadingAndRemoving(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	dir := t.TempDir()
	if err := (sample.SNOMED{Concepts: 400, Date: "20260101"}).Write(dir); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	var wait sync.WaitGroup
	counts := make([]map[string]int, 4)
	for i := range counts {
		counts[i] = map[string]int{}
		wait.Go(func() {
			for !stop.Load() {
				status, o := w.get(codeSystemValidate, "url", sct, "code", sample.ID(5, "10"))
				counts[i][short(status, o)]++
				status, o = w.get(setValidate, "url", sct+"?fhir_vs=isa/138875005", "system", sct, "code", sample.ID(5, "10"))
				counts[i]["set "+short(status, o)]++
			}
		})
	}
	for range 6 {
		id := w.load("snomed", dir, source.Options{Complete: true}).Load
		time.Sleep(50 * time.Millisecond)
		if ok, err := load.Remove(t.Context(), w.db, id); !ok || err != nil {
			t.Error(ok, err)
		}
	}
	stop.Store(true)
	wait.Wait()
	all := map[string]int{}
	for _, c := range counts {
		for k, n := range c {
			all[k] += n
		}
	}
	for k := range all {
		if !slices.Contains([]string{"yes", "404 not-found", "set yes", "set 422 incomplete"}, k) {
			t.Errorf("wrong answers: %v", all)
		}
	}
	if all["yes"] == 0 || all["404 not-found"] == 0 {
		t.Errorf("not both states were seen: %v", all)
	}
}

func TestSearchAndRead(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	w.snomed(sample.SNOMED{Concepts: 100, Date: "20260101"})
	w.others()
	entries := func(path string, pairs ...string) []map[string]any {
		t.Helper()
		status, o := w.get(path, pairs...)
		if status != 200 || o["type"] != "searchset" {
			t.Fatalf("%s %v: %d %v", path, pairs, status, o)
		}
		var all []map[string]any
		list, _ := o["entry"].([]any)
		for _, e := range list {
			all = append(all, e.(map[string]any)["resource"].(map[string]any))
		}
		return all
	}
	// As the engine asks.
	e := entries("CodeSystem", "url", sct, "_elements", "url,content", "_count", "20")
	if len(e) != 1 || e[0]["url"] != sct || e[0]["content"] != "complete" || e[0]["title"] != nil {
		t.Errorf("%v", e)
	}
	if e := entries("CodeSystem", "url", "http://example.org/animals"); e[0]["content"] != "fragment" {
		t.Errorf("a file that nobody called complete: %v", e)
	}
	if n := len(entries("CodeSystem")); n != 7 {
		t.Errorf("%d code systems", n)
	}
	if n := len(entries("CodeSystem", "_count", "5", "_offset", "5")); n != 2 {
		t.Errorf("%d code systems on page 2", n)
	}
	v := entries("ValueSet", "url", "http://example.org/vs/colours", "_elements", "url,content")
	if len(v) != 1 || v[0]["url"] == nil || v[0]["compose"] != nil {
		t.Errorf("%v", v)
	}
	for path, id := range map[string]any{"ValueSet/": v[0]["id"], "CodeSystem/": e[0]["id"]} {
		if status, o := w.get(path + id.(string)); status != 200 || o["url"] == nil {
			t.Errorf("read: %d %v", status, o)
		}
		if status, _ := w.get(path + "999"); status != 404 {
			t.Errorf("a missing one: %d", status)
		}
	}
	if n := len(entries("ValueSet", "url", sct+"?fhir_vs=isa/138875005")); n != 1 {
		t.Error("the engine would not believe answers about SNOMED CT's own value sets")
	}
	if n := len(entries("ValueSet", "url", sct+"?fhir_vs=ecl/x")); n != 0 {
		t.Error("it claims a value set that it does not understand")
	}
	w.want("422 not-supported", "CodeSystem", "name", "x")
	if status, o := w.get("metadata"); status != 200 || o["fhirVersion"] != "4.0.1" {
		t.Errorf("%d %v", status, o)
	}
	if status, o := w.get("metadata", "mode", "terminology"); status != 200 || o["resourceType"] != "TerminologyCapabilities" {
		t.Errorf("%d %v", status, o)
	}
	if status, _ := w.get("Patient"); status != 404 {
		t.Errorf("%d", status)
	}
}

func TestTokenLogsAndLimits(t *testing.T) {
	const token = "made-up-token-of-a-test"
	w := start(t, token)
	w.snomed(sample.SNOMED{Concepts: 100, Date: "20260101"})
	ask := func(header, secret string) string {
		r, _ := http.NewRequest("GET", w.url+"CodeSystem/$validate-code?url="+sct+"&code="+secret, nil)
		r.Header.Set("Authorization", header)
		res, err := http.DefaultClient.Do(r)
		status, o := w.read(res, err)
		if status != 200 && strings.Contains(fmt.Sprint(o), secret) {
			t.Errorf("the error repeats the code: %v", o)
		}
		return short(status, o)
	}
	right := sample.ID(5, "10")
	for header, want := range map[string]string{"": "401 login", "Bearer wrong": "401 login", token: "401 login", "Bearer " + token: "yes", "bearer " + token: "yes"} {
		if got := ask(header, right); got != want {
			t.Errorf("%q: %s, not %s", header, got, want)
		}
	}
	if got := ask("Bearer "+token, "secret:words"); got != "no" {
		t.Error(got)
	}
	if got := ask("Bearer "+token, right+":"+right+"="+right); got != "422 incomplete" {
		t.Error(got)
	}
	for _, s := range []string{right, "secret", token, "snomed"} {
		if strings.Contains(w.logs.String(), s) {
			t.Errorf("the log has %q: %s", s, w.logs)
		}
	}
	if !strings.Contains(w.logs.String(), "$validate-code") {
		t.Errorf("the log says nothing: %s", w.logs)
	}

	// Too slow is a clear answer, not a silence that makes the engine stop asking.
	old := Timeout
	defer func() { Timeout = old }()
	Timeout = 200 * time.Millisecond
	tx, err := w.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "LOCK TABLE concept"); err != nil {
		t.Fatal(err)
	}
	if got := ask("Bearer "+token, right); got != "422 too-costly" {
		t.Error(got)
	}
	_ = tx.Rollback(t.Context())
	if got := ask("Bearer "+token, right); got != "yes" {
		t.Error(got)
	}
}
