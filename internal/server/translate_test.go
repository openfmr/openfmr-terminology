package server

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openfmr/openfmr-terminology/internal/sample"
	"github.com/openfmr/openfmr-terminology/internal/source"
)

const translateCode = "ConceptMap/$translate"

// conceptMaps loads maps, given as JSON without the resourceType.
func (w *world) conceptMaps(list ...string) {
	w.t.Helper()
	dir := w.t.TempDir()
	for i, s := range list {
		_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", i)), []byte(`{"resourceType":"ConceptMap","status":"active",`+s+`}`), 0o600)
	}
	w.load("fhir", dir, source.Options{})
}

// matches gives each match as "equivalence system code display", sorted.
func matches(o map[string]any) []string {
	all := []string{}
	list, _ := o["parameter"].([]any)
	for _, x := range list {
		x := x.(map[string]any)
		if x["name"] != "match" {
			continue
		}
		var equivalence any = "-"
		concept := map[string]any{}
		for _, p := range x["part"].([]any) {
			switch p := p.(map[string]any); p["name"] {
			case "equivalence":
				equivalence = p["valueCode"]
			case "concept":
				concept = p["valueCoding"].(map[string]any)
			}
		}
		one := fmt.Sprint(equivalence)
		for _, k := range []string{"system", "code", "display"} {
			if v, ok := concept[k]; ok {
				one += " " + v.(string)
			}
		}
		all = append(all, one)
	}
	slices.Sort(all)
	return all
}

func TestTranslate(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	dir := t.TempDir()
	if err := (sample.SNOMED{Concepts: 300, Date: "20260101", Maps: true}).Write(dir); err != nil {
		t.Fatal(err)
	}
	w.load("snomed", dir, source.Options{Complete: true, MapSystems: map[string]string{sample.MapTo: mms}})
	w.others()
	const animals = "http://example.org/animals"
	w.conceptMaps(
		`"url":"http://example.org/cm/a","version":"1","sourceUri":"http://example.org/vs/colours","targetCanonical":"http://example.org/vs/animals|1","group":[{"source":"`+color+`","target":"`+animals+`","element":[
			{"code":"red","target":[{"code":"B","equivalence":"wider","comment":"Birds can be red"},{"code":"C","display":"Kitty","equivalence":"narrower"}]},
			{"code":"blue","target":[{"equivalence":"unmatched"}]},{"code":"colour"}]}]`,
		`"url":"http://example.org/cm/needs","group":[{"source":"`+color+`","target":"http://example.org/needs","element":[{"code":"red","target":[{"code":"x","equivalence":"equal","dependsOn":[{"property":"http://example.org/p","value":"1"}]}]}]}]`,
		`"url":"http://example.org/cm/same","group":[{"source":"`+color+`","target":"http://example.org/same","element":[{"code":"red","target":[{"code":"rouge","equivalence":"equal","product":[{"property":"http://example.org/p","system":"http://example.org/q","value":"v"}]}]}],"unmapped":{"mode":"provided"}}]`,
		`"url":"http://example.org/cm/fixed","group":[{"source":"`+color+`","target":"http://example.org/fixed","unmapped":{"mode":"fixed","code":"other","display":"Other"}}]`,
		`"url":"http://example.org/cm/further","group":[{"source":"`+color+`","target":"http://example.org/further","unmapped":{"mode":"other-map","url":"http://example.org/cm/a"}}]`,
		`"url":"http://example.org/cm/r5","group":[{"source":"`+color+`","target":"http://example.org/r5","element":[{"code":"red","target":[{"code":"x","relationship":"equivalent"}]}]}]`,
		`"url":"http://example.org/cm/changed","modifierExtension":[{"url":"http://example.org/not"}],"group":[]`,
		`"url":"http://example.org/cm/unloaded","group":[{"source":"http://example.org/unloaded","target":"`+animals+`","element":[{"code":"Ab","target":[{"code":"A","equivalence":"equal"}]}]}]`)
	ask := func(want string, list []string, pairs ...string) map[string]any {
		t.Helper()
		o := w.want(want, translateCode, pairs...)
		if got := matches(o); !slices.Equal(got, append([]string{}, list...)) {
			t.Errorf("%q: %q, not %q", pairs, got, list)
		}
		return o
	}
	a := "http://example.org/cm/a"
	o := ask("yes", []string{"narrower " + animals + " C Kitty", "wider " + animals + " B Made-up bird, small"}, "url", a, "system", color, "code", "red")
	if s := fmt.Sprint(o); !strings.Contains(s, "Birds can be red") || !strings.Contains(s, a+"|1") {
		t.Errorf("no comment or source: %s", s)
	}
	ask("no", []string{"unmatched"}, "url", a, "system", color, "code", "blue")
	ask("no", nil, "url", a, "system", color, "code", "colour")
	ask("no", nil, "url", a, "system", color, "code", "pink") // does not exist
	ask("no", nil, "url", a, "system", animals, "code", "A")  // it is no map from there
	// In reverse, wider becomes narrower.
	ask("yes", []string{"narrower " + color + " red Red"}, "url", a, "system", animals, "code", "B", "reverse", "true")
	ask("no", nil, "url", a, "system", animals, "code", "A", "reverse", "true")
	ask("yes", []string{"equal http://example.org/same rouge"}, "url", "http://example.org/cm/same", "system", color, "code", "red")
	ask("yes", []string{"- http://example.org/same blue"}, "url", "http://example.org/cm/same", "system", color, "code", "blue")
	ask("no", nil, "url", "http://example.org/cm/same", "system", color, "code", "pink")
	ask("yes", []string{"- http://example.org/fixed other Other"}, "url", "http://example.org/cm/fixed", "system", color, "code", "blue")
	// By code system or value set, without naming the map.
	ask("yes", []string{"narrower " + animals + " C Kitty", "wider " + animals + " B Made-up bird, small"}, "targetsystem", animals, "system", color, "code", "red")
	ask("yes", []string{"narrower " + animals + " C Kitty", "wider " + animals + " B Made-up bird, small"}, "target", "http://example.org/vs/animals", "source", "http://example.org/vs/colours", "system", color, "code", "red")
	ask("yes", []string{"equal " + animals + " A Made-up animal"}, "system", "http://example.org/unloaded", "code", "Ab")
	for _, x := range [][]string{
		{"422 not-supported", "url", "http://example.org/cm/needs", "system", color, "code", "red"},
		{"422 not-supported", "url", "http://example.org/cm/further", "system", color, "code", "red"},
		{"422 not-supported", "url", "http://example.org/cm/same", "system", "http://example.org/same", "code", "blue", "reverse", "true"},
		{"422 not-supported", "url", "http://example.org/cm/r5", "system", color, "code", "red"},
		{"422 not-supported", "url", "http://example.org/cm/changed", "system", color, "code", "red"},
		{"422 incomplete", "url", "http://example.org/cm/unloaded", "system", "http://example.org/unloaded", "code", "AB"},
		{"422 not-supported", "url", a, "system", color, "code", "red", "something", "else"},
		{"422 not-supported", "url", a, "system", color, "code", "red", "target", "x", "reverse", "true"},
		{"404 not-found", "url", "http://example.org/cm/none", "system", color, "code", "red"},
		{"404 not-found", "url", a, "conceptMapVersion", "2", "system", color, "code", "red"},
		{"404 not-found", "url", a, "target", "http://example.org/vs/other", "system", color, "code", "red"},
		{"404 not-found", "system", icd, "code", "Z98"},
		{"400 invalid", "url", a, "code", "red"}, {"400 invalid", "url", a, "system", color},
	} {
		w.want(x[0], translateCode, x[1:]...)
	}

	// The maps of SNOMED CT itself.
	own := sct + "?fhir_cm="
	id := func(n int) string { return sample.ID(n, "10") }
	name := func(n int) string {
		_, o := w.get(codeSystemValidate, "url", sct, "code", id(n))
		return fmt.Sprint(parameter(o, "display"))
	}
	ask("yes", []string{"equal " + sct + " " + id(48) + " " + name(48)}, "url", own+sample.SameAs, "system", sct, "code", id(49))
	ask("yes", []string{"equal " + sct + " " + id(49) + " " + name(49)}, "url", first+"?fhir_cm="+sample.SameAs, "system", sct, "code", id(48), "reverse", "true")
	ask("no", nil, "url", own+sample.SameAs, "system", sct, "code", id(5))
	ask("yes", []string{"relatedto " + mms + " ZZ10 Made-up fever"}, "url", own+sample.MapTo, "system", sct, "code", id(5))
	ask("yes", []string{"relatedto " + sct + " " + id(5) + " " + name(5), "relatedto " + sct + " " + id(6) + " " + name(6)}, "system", mms, "code", "ZZ10", "targetsystem", sct, "reverse", "true")
	w.want("422 incomplete", translateCode, "system", mms, "code", "zz10", "reverse", "true") // WHO does not say whether capital letters matter
	// Nobody said which code system this one is from.
	w.want("422 incomplete", translateCode, "url", own+sample.MapFrom, "system", "http://example.org/old", "code", "old-8")
	ask("yes", []string{"relatedto old-8"}, "url", own+sample.MapFrom, "system", sct, "code", id(8), "reverse", "true")
	w.want("422 not-supported", translateCode, "url", own+sample.MapRules, "system", sct, "code", id(5))
	w.want("422 not-supported", translateCode, "url", own+sample.WasA, "system", sct, "code", id(49))
	w.want("404 not-found", translateCode, "url", own+id(3), "system", sct, "code", id(5))
	w.want("404 not-found", translateCode, "url", later+"?fhir_cm="+sample.SameAs, "system", sct, "code", id(49))
	// Without a map that is named, one with rules could have a match, so there is no "no".
	w.want("422 not-supported", translateCode, "system", sct, "code", id(100))

	// Finding maps.
	find := func(n int, pairs ...string) []any {
		t.Helper()
		_, o := w.get("ConceptMap", pairs...)
		list, _ := o["entry"].([]any)
		if len(list) != n {
			t.Errorf("%q: %d maps, not %d", pairs, len(list), n)
		}
		return list
	}
	found := find(1, "url", a)
	if len(found) == 1 {
		if status, o := w.get("ConceptMap/" + found[0].(map[string]any)["resource"].(map[string]any)["id"].(string)); status != 200 || o["url"] != a || o["resourceType"] != "ConceptMap" {
			t.Errorf("not read: %d %v", status, o)
		}
	}
	find(1, "url", own+sample.MapTo)
	find(0, "url", own+sample.MapRules)
	find(0, "url", "http://example.org/vs/colours")

	// Loaded before the server could translate.
	for _, sql := range []string{"DELETE FROM concept_map WHERE url = '" + a + "'", "UPDATE version SET mapped = false"} {
		if _, err := w.db.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	w.want("422 incomplete", translateCode, "url", a, "system", color, "code", "red")
	w.want("422 incomplete", translateCode, "url", own+sample.SameAs, "system", sct, "code", id(49))
}

// TestRandomMaps compares with walking through the JSON of each map.
func TestRandomMaps(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	r := rand.New(rand.NewPCG(3, 4))
	type target struct {
		Code        string `json:"code,omitempty"`
		Equivalence string `json:"equivalence"`
	}
	type element struct {
		Code   string   `json:"code"`
		Target []target `json:"target,omitempty"`
	}
	type group struct {
		Source  string    `json:"source"`
		Target  string    `json:"target"`
		Element []element `json:"element"`
	}
	system := func() string { return fmt.Sprintf("http://example.org/s%d", r.IntN(3)) }
	code := func() string { return fmt.Sprintf("c%d", r.IntN(8)) }
	close := []string{"relatedto", "equivalent", "equal", "wider", "subsumes", "narrower", "specializes", "inexact", "unmatched", "disjoint"}
	var maps [][]group
	var bodies []string
	for i := range 25 {
		var groups []group
		for range 1 + r.IntN(3) {
			g := group{Source: system(), Target: system()}
			for range r.IntN(8) {
				e := element{Code: code()}
				for range r.IntN(4) {
					x := target{Code: code(), Equivalence: close[r.IntN(len(close))]}
					if x.Equivalence == "unmatched" {
						x.Code = ""
					}
					e.Target = append(e.Target, x)
				}
				g.Element = append(g.Element, e)
			}
			groups = append(groups, g)
		}
		b, _ := json.Marshal(groups)
		maps, bodies = append(maps, groups), append(bodies, fmt.Sprintf(`"url":"http://example.org/m%d","group":%s`, i, b))
	}
	w.conceptMaps(bodies...)
	back := map[string]string{"wider": "narrower", "narrower": "wider", "subsumes": "specializes", "specializes": "subsumes"}
	yes := 0
	for range 700 {
		from, asked, to, reverse := system(), code(), "", r.IntN(2) == 0
		if r.IntN(2) == 0 {
			to = system()
		}
		only := r.IntN(len(maps)+6) - 6 // below 0: all of them
		want, result, fits := []string{}, false, false
		for i, m := range maps {
			if only >= 0 && i != only {
				continue
			}
			for _, g := range m {
				a, b := g.Source, g.Target
				if reverse {
					a, b = b, a
				}
				if a != from {
					continue
				}
				fits = true
				if to != "" && b != to {
					continue
				}
				for _, e := range g.Element {
					for _, x := range e.Target {
						none := x.Equivalence == "unmatched" || x.Equivalence == "disjoint"
						switch {
						case !reverse && e.Code == asked:
							one := x.Equivalence
							if x.Code != "" {
								one += " " + b + " " + x.Code
							}
							want, result = append(want, one), result || !none
						case reverse && x.Code == asked && !none:
							e2 := x.Equivalence
							if turned, ok := back[e2]; ok {
								e2 = turned
							}
							want, result = append(want, e2+" "+b+" "+e.Code), true
						}
					}
				}
			}
		}
		slices.Sort(want)
		pairs := []string{"system", from, "code", asked, "reverse", fmt.Sprint(reverse)}
		if to != "" {
			pairs = append(pairs, "targetsystem", to)
		}
		if only >= 0 {
			pairs = append(pairs, "url", fmt.Sprintf("http://example.org/m%d", only))
		} else if !fits {
			w.want("404 not-found", translateCode, pairs...)
			continue
		}
		expected := "no"
		if result {
			expected = "yes"
			yes++
		}
		if got := matches(w.want(expected, translateCode, pairs...)); !slices.Equal(got, want) {
			t.Errorf("%q: %q, not %q", pairs, got, want)
		}
	}
	if yes < 150 || yes > 600 {
		t.Errorf("%d of 700 questions had a match", yes)
	}
}
