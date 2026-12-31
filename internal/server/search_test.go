package server

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr-terminology/internal/answer"
	"github.com/openfmr/openfmr-terminology/internal/sample"
	"github.com/openfmr/openfmr-terminology/internal/words"
)

// facts reads the properties of $lookup, as code=value, with > in front of those in a group.
func facts(o map[string]any) []string {
	var all []string
	var one func(prefix string, part any)
	one = func(prefix string, part any) {
		var code, value any
		for _, x := range part.([]any) {
			x := x.(map[string]any)
			switch x["name"] {
			case "code":
				code = x["valueCode"]
			case "subproperty":
				one(">", x["part"])
			case "value":
				for k, v := range x {
					if k != "name" {
						value = v
					}
				}
			}
		}
		if value != nil {
			all = append(all, fmt.Sprintf("%s%v=%v", prefix, code, value))
		}
	}
	for _, x := range o["parameter"].([]any) {
		if x := x.(map[string]any); x["name"] == "property" {
			one("", x["part"])
		}
	}
	return all
}

func TestLookup(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	w.snomed(sample.SNOMED{Concepts: 300, Date: "20260101"})
	w.others()
	look := func(system, code string, more ...string) map[string]any {
		t.Helper()
		status, o := w.get("CodeSystem/$lookup", append([]string{"system", system, "code", code}, more...)...)
		if status != 200 {
			t.Fatalf("%s %s: %d %v", system, code, status, o)
		}
		return o
	}
	want := func(o map[string]any, list ...string) {
		t.Helper()
		got := facts(o)
		for _, x := range list {
			if !slices.Contains(got, x) {
				t.Errorf("%q is missing in %q", x, got)
			}
		}
	}
	o := look(color, "red")
	if parameter(o, "name") != "Colours" || parameter(o, "display") != "Red" || parameter(o, "version") != "1" {
		t.Errorf("%v", o)
	}
	want(o, "wavelength=700", "inactive=false", "parent=colour")
	if o := look(color, "red", "displayLanguage", "es-MX, en;q=0.5"); parameter(o, "display") != "Rojo" {
		t.Errorf("not in the language: %v", o)
	}
	if o := look(color, "blue", "displayLanguage", "es"); parameter(o, "display") != "Blue" {
		t.Errorf("without a translation: %v", o)
	}
	want(look(color, "colour", "property", "child"), "child=red", "child=blue")
	if got := facts(look(color, "red", "property", "wavelength")); !slices.Equal(got, []string{"wavelength=700"}) {
		t.Errorf("more than was asked for: %q", got)
	}
	// WHO wants code, title and URI together.
	want(look(mms, "ZZ10"), "uri=http://id.who.int/icd/release/11/mms/9990003", "parent=BlockL1-ZZ1")
	if o := w.want("yes", codeSystemValidate, "url", mms, "code", "ZZ10"); parameter(o, "uri") == nil || parameter(o, "display") == nil {
		t.Errorf("no URI: %v", o)
	}
	if _, o := w.get("ValueSet/$expand", "url", "http://example.org/vs/colours"); strings.Contains(fmt.Sprint(o), "contains.property") {
		t.Error("a URI outside of ICD-11")
	}
	want(look("http://loinc.org", "99901-1"), "COMPONENT=Madeupin", "SYSTEM=Ser")
	if o := look("http://loinc.org", "99901-1", "displayLanguage", "es"); parameter(o, "display") != "Inventina en suero" {
		t.Errorf("%v", o)
	}
	// Code 100 has a relationship and a number in group 1.
	want(look(sct, sample.ID(100, "10")), ">363698007="+sample.ID(0, "10"), ">363698007=5.5", "sufficientlyDefined=false")
	if o := look(sct, sample.ID(3, "10"), "displayLanguage", "es"); parameter(o, "display") != "Hallazgo inventado número 3" {
		t.Errorf("%v", o)
	}
	const gb = "en-x-sctlang-90000000-00005080-04"
	if o := look(sct, sample.ID(3, "10"), "displayLanguage", gb); !strings.HasPrefix(fmt.Sprint(parameter(o, "display")), "Made-up") {
		t.Errorf("%v", o)
	}
	for want, pairs := range map[string][]string{
		"404 not-found":     {"system", color, "code", "pink"},
		"422 not-supported": {"system", color, "code", "red", "property", "smell"},
		"422 incomplete":    {"system", "http://example.org/animals", "code", "zebra"},
		"400 invalid":       {"system", color, "code", "red", "displayLanguage", "no language"},
	} {
		w.want(want, "CodeSystem/$lookup", pairs...)
	}
}

func TestSearch(t *testing.T) {
	old, part := answer.Common, answer.Part
	defer func() { answer.Common, answer.Part = old, part }()
	answer.Part = 100                            // there are only a few names here
	for _, answer.Common = range []int{old, 1} { // the way for rare words, and the way for common ones
		t.Run(fmt.Sprint(answer.Common), searchWords)
	}
}

func searchWords(t *testing.T) {
	w := start(t, "")
	w.snomed(sample.SNOMED{Concepts: 300, Date: "20260101"})
	w.others()
	search := func(address, typed string, more ...string) []string {
		t.Helper()
		status, o := w.get("ValueSet/$expand", append([]string{"url", address, "filter", typed, "count", "20"}, more...)...)
		if status != 200 {
			t.Fatalf("%q: %d %v", typed, status, o)
		}
		return codes(o)
	}
	w.sets(`"url":"http://example.org/mms","compose":{"include":[{"system":"`+mms+`"}]}`,
		`"url":"http://example.org/fever","compose":{"include":[{"system":"`+mms+`","filter":[{"property":"concept","op":"is-a","value":"ZZ10"}]}]}`)
	for _, x := range [][3]string{
		{sct + "?fhir_vs", "num 30 hall", sample.ID(30, "10")}, // no accent, any order, the start of words
		{sct + "?fhir_vs", "NÚMERO 30", sample.ID(30, "10")},
		{sct + "?fhir_vs", sample.ID(7, "10"), sample.ID(7, "10")}, // the code itself
		{"http://example.org/mms", "fev", "ZZ10 ZZ10.0 ZZ10.Z"},    // the shortest name first
		{"http://example.org/mms", "mild fever", "ZZ10.0"},
		{"http://example.org/mms", "ever", ""},  // not the start of a word
		{"http://example.org/mms", "quiet", ""}, // a block has no code
		{"http://example.org/mms", "cough", "ZZ11"},
		{"http://example.org/fever", "cough", ""}, // outside of the value set
		{"http://example.org/vs/colours", "roj", "red"},
		{"http://loinc.org/vs", "suero", "99901-1"},
	} {
		if got := strings.Join(search(x[0], x[1]), " "); got != x[2] {
			t.Errorf("%s %q: %q, not %q", x[0], x[1], got, x[2])
		}
	}
	w.want("400 invalid", "ValueSet/$expand", "url", sct+"?fhir_vs", "filter", "-")
	_, o := w.get("ValueSet/$expand", "url", "http://example.org/vs/colours", "displayLanguage", "es", "includeDesignations", "true", "filter", "red")
	if s := fmt.Sprint(o["expansion"].(map[string]any)["contains"]); !strings.Contains(s, "display:Rojo") || !strings.Contains(s, "designation:") {
		t.Errorf("no translation: %s", s)
	}
	if _, o := w.get("ValueSet/$expand", "url", "http://example.org/fever"); !strings.Contains(fmt.Sprint(o), "mms/9990003") {
		t.Errorf("no URI in the list: %v", o)
	}
	if _, err := w.db.Exec(t.Context(), "UPDATE version SET searchable = false WHERE url = $1", mms); err != nil {
		t.Fatal(err)
	}
	w.want("422 incomplete", "ValueSet/$expand", "url", "http://example.org/mms", "filter", "fev")

	// Inactive codes come last, also if their names are short.
	if _, err := w.db.Exec(t.Context(), "UPDATE concept c SET inactive = true FROM version v WHERE v.id = c.version_id AND v.url = $1 AND c.id % 3 = 0", sct); err != nil {
		t.Fatal(err)
	}
	// Random letters: the same codes as when every name is compared, one by one.
	rows, err := w.db.Query(t.Context(), `SELECT code, display FROM concept c JOIN version v ON v.id = c.version_id WHERE v.url = $1
		UNION ALL SELECT code, value FROM concept c JOIN version v ON v.id = c.version_id JOIN name n ON n.load_id = c.load_id AND n.concept = c.id WHERE v.url = $1`, sct)
	if err != nil {
		t.Fatal(err)
	}
	type one struct{ Code, Name string }
	names, err := pgx.CollectRows(rows, pgx.RowToStructByPos[one])
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(5, 6))
	some := 0
	for range 80 {
		var typed []string
		of := words.Split(names[r.IntN(len(names))].Name)
		for range 1 + r.IntN(3) {
			x := []rune(of[r.IntN(len(of))])
			typed = append(typed, string(x[:1+r.IntN(len(x))]))
		}
		want := map[string]bool{}
		for _, n := range names {
			have := words.Split(n.Name)
			if !slices.ContainsFunc(typed, func(q string) bool {
				return !slices.ContainsFunc(have, func(h string) bool { return strings.HasPrefix(h, q) })
			}) {
				want[n.Code] = true
			}
		}
		_, o := w.get("ValueSet/$expand", "url", sct+"?fhir_vs", "filter", strings.Join(typed, " "), "count", "1000")
		got := codes(o)
		// A short page is the start of the whole list, or a later part of it.
		for range 3 {
			count, offset := 1+r.IntN(8), r.IntN(4)
			_, o := w.get("ValueSet/$expand", "url", sct+"?fhir_vs", "filter", strings.Join(typed, " "), "count", fmt.Sprint(count), "offset", fmt.Sprint(offset))
			if page, whole := codes(o), got[min(offset, len(got)):min(offset+count, len(got))]; !slices.Equal(page, whole) {
				t.Errorf("%q, %d after %d: %q, not %q", typed, count, offset, page, whole)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, slices.Sorted(maps.Keys(want))) {
			t.Errorf("%q: %d codes, not %d", typed, len(got), len(want))
		}
		if len(want) > 0 && len(want) < 300 {
			some++
		}
	}
	if some < 20 {
		t.Errorf("only %d searches found some codes, but not all", some)
	}
}
