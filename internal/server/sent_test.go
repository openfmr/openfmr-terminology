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

// ask sends a question with definitions. Pairs are parameters, and those with a { are resources.
func (w *world) ask(path string, pairs ...string) (int, map[string]any) {
	w.t.Helper()
	var list []map[string]any
	for i := 0; i < len(pairs); i += 2 {
		kind, value := "valueString", any(pairs[i+1])
		if strings.HasPrefix(pairs[i+1], "{") {
			kind, value = "resource", json.RawMessage(pairs[i+1])
		}
		list = append(list, map[string]any{"name": pairs[i], kind: value})
	}
	b, err := json.Marshal(map[string]any{"resourceType": "Parameters", "parameter": list})
	if err != nil {
		w.t.Fatal(err)
	}
	return w.post(path, string(b))
}

func (w *world) wantAsk(want, path string, pairs ...string) map[string]any {
	w.t.Helper()
	status, o := w.ask(path, pairs...)
	got := short(status, o)
	if status == 200 && o["resourceType"] == "ValueSet" {
		got = fmt.Sprint(codes(o))
	}
	if got != want {
		w.t.Errorf("%s %q: %s, not %s: %v", path, pairs, got, want, o)
	}
	return o
}

const expandSet, shapes = "ValueSet/$expand", "http://example.org/shapes"

func shapeSystem(version, more, concepts string) string {
	return `{"resourceType":"CodeSystem","status":"active","url":"` + shapes + `","version":"` + version + `","content":"complete","caseSensitive":true,` + more + `"concept":[` + concepts + `]}`
}

func setOf(name, more, compose string) string {
	return `{"resourceType":"ValueSet","status":"active","url":"http://example.org/` + name + `",` + more + `"compose":{` + compose + `}}`
}

func TestDefinitionsInTheQuestion(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	w.others()
	round := shapeSystem("1", "", `{"code":"round","display":"Round","concept":[{"code":"ball","display":"Ball O'Neill \\"},{"code":"ring"}]},{"code":"flat"}`)
	rounds := setOf("rounds", `"version":"3",`, `"include":[{"system":"`+shapes+`","filter":[{"property":"concept","op":"descendent-of","value":"round"}]}]`)
	w.wantAsk("yes", codeSystemValidate, "url", shapes, "code", "ball", "tx-resource", round)
	w.wantAsk("no", codeSystemValidate, "url", shapes, "code", "cube", "tx-resource", round)
	w.wantAsk("404 not-found", codeSystemValidate, "url", shapes, "code", "ball") // it was not saved
	w.wantAsk("subsumes", "CodeSystem/$subsumes", "system", shapes, "codeA", "round", "codeB", "ring", "tx-resource", round)
	w.wantAsk("yes", setValidate, "url", "http://example.org/rounds", "system", shapes, "code", "ball", "tx-resource", round, "tx-resource", rounds)
	w.wantAsk("no", setValidate, "url", "http://example.org/rounds", "system", shapes, "code", "flat", "tx-resource", round, "tx-resource", rounds)
	w.wantAsk("[ball ring]", expandSet, "url", "http://example.org/rounds|3", "tx-resource", round, "tx-resource", rounds)
	w.wantAsk("404 not-found", expandSet, "url", "http://example.org/rounds|4", "tx-resource", round, "tx-resource", rounds)
	w.wantAsk("[ball]", expandSet, "url", "http://example.org/rounds", "filter", "o'ne", "tx-resource", round, "tx-resource", rounds)
	if o := w.wantAsk("<nil>", "CodeSystem/$lookup", "system", shapes, "code", "ball", "tx-resource", round); parameter(o, "display") != `Ball O'Neill \` {
		t.Errorf("$lookup: %v", o)
	}
	if status, o := w.get("CodeSystem", "url", shapes); status != 200 || o["total"] != 0.0 {
		t.Errorf("it was saved: %v", o)
	}

	// The value set itself, also without an address, and together with what is loaded.
	w.wantAsk("[ball ring]", expandSet, "valueSet", rounds, "tx-resource", round)
	w.wantAsk("[ball ring]", expandSet, "url", "http://example.org/rounds", "valueSet", rounds, "tx-resource", round)
	w.wantAsk("400 invalid", expandSet, "url", "http://example.org/other", "valueSet", rounds, "tx-resource", round)
	mixed := `{"resourceType":"ValueSet","compose":{"include":[{"system":"` + color + `","concept":[{"code":"red"}]},{"valueSet":["http://example.org/rounds"]}]}}`
	w.wantAsk("[red ball ring]", expandSet, "valueSet", mixed, "tx-resource", round, "tx-resource", rounds)
	w.wantAsk("yes", setValidate, "valueSet", mixed, "system", color, "code", "red", "tx-resource", round, "tx-resource", rounds)
	w.wantAsk("422 not-supported", codeSystemValidate, "url", color, "code", "red", "valueSet", mixed)

	// For this question it replaces the same version that is loaded, and nothing else.
	red := strings.NewReplacer(shapes, color, `"version":"1"`, `"version":"`+w.version(color)+`"`).Replace(shapeSystem("1", "", `{"code":"crimson"}`))
	w.wantAsk("yes", codeSystemValidate, "url", color, "code", "crimson", "tx-resource", red)
	w.wantAsk("no", codeSystemValidate, "url", color, "code", "red", "tx-resource", red)
	w.wantAsk("yes", codeSystemValidate, "url", color, "code", "red")

	m := `{"resourceType":"ConceptMap","url":"http://example.org/cm/shapes","group":[{"source":"` + shapes + `","target":"` + color + `","element":[{"code":"ball","target":[{"code":"red","equivalence":"wider"}]}]}]}`
	w.wantAsk("yes", "ConceptMap/$translate", "system", shapes, "code", "ball", "tx-resource", round, "tx-resource", m)
	w.wantAsk("yes", "ConceptMap/$translate", "url", "http://example.org/cm/shapes", "system", color, "code", "red", "reverse", "true", "tx-resource", m)
	w.wantAsk("no", "ConceptMap/$translate", "url", "http://example.org/cm/shapes", "system", shapes, "code", "ring", "tx-resource", round, "tx-resource", m)
	w.wantAsk("404 not-found", "ConceptMap/$translate", "url", "http://example.org/cm/shapes", "system", shapes, "code", "ball")

	// What can't be used is refused, and not ignored.
	for name, x := range map[string][2]string{
		"another kind":   {"422 invalid", `{"resourceType":"Patient"}`},
		"no address":     {"422 invalid", `{"resourceType":"CodeSystem","content":"complete"}`},
		"supplement":     {"422 not-supported", `{"resourceType":"CodeSystem","url":"http://example.org/more","content":"supplement","supplements":"` + shapes + `"}`},
		"other meaning":  {"422 invalid", shapeSystem("2", "", `{"code":"x","modifierExtension":[{"url":"http://example.org/not"}]}`)},
		"a code twice":   {"422 invalid", shapeSystem("2", "", `{"code":"x"},{"code":"x"}`)},
		"another round":  {"422 invalid", shapeSystem("1", "", `{"code":"x"}`)},
		"only a part":    {"yes", strings.Replace(shapeSystem("0", "", `{"code":"x"}`), "complete", "fragment", 1)},
		"the same again": {"yes", round},
	} {
		if status, o := w.ask(codeSystemValidate, "url", shapes, "code", "ball", "tx-resource", round, "tx-resource", x[1]); short(status, o) != x[0] {
			t.Errorf("%s: %s, not %s: %v", name, short(status, o), x[0], o)
		}
	}
	part := strings.Replace(round, "complete", "fragment", 1)
	w.wantAsk("422 incomplete", codeSystemValidate, "url", shapes, "code", "cube", "tx-resource", part)

	// A long line of codes, each under the one before, would be a lot of work.
	var line []string
	for i := range 3000 {
		line = append(line, fmt.Sprintf(`{"code":"c%d","property":[{"code":"parent","valueCode":"c%d"}]}`, i, max(0, i-1)))
	}
	w.wantAsk("422 too-costly", codeSystemValidate, "url", shapes, "code", "c1", "tx-resource", shapeSystem("1", "", strings.Join(line, ",")))
	if strings.Contains(w.logs.String(), "ball") {
		t.Error("the log has a code")
	}
}

// version returns the version of a loaded code system.
func (w *world) version(url string) string {
	w.t.Helper()
	var v string
	if err := w.db.QueryRow(w.t.Context(), "SELECT version FROM version WHERE url = $1", url).Scan(&v); err != nil {
		w.t.Fatal(err)
	}
	return v
}

// The same random definitions, sent and loaded, must give the same answers.
func TestSentAndLoadedAgree(t *testing.T) {
	t.Parallel()
	loaded, empty := start(t, ""), start(t, "")
	seed := rand.Uint64()
	r := rand.New(rand.NewPCG(seed, 1))
	defer func() {
		if t.Failed() {
			t.Logf("seed %d", seed)
		}
	}()
	all := []string{"nothing"}
	var concepts []string
	for i := range 40 {
		code := fmt.Sprintf("C%d", i)
		var has []string
		if i > 0 {
			for range r.IntN(3) {
				has = append(has, fmt.Sprintf(`{"code":"parent","valueCode":%q}`, all[1+r.IntN(i)]))
			}
		}
		if r.IntN(3) == 0 {
			has = append(has, fmt.Sprintf(`{"code":"status","valueCode":%q}`, []string{"active", "retired", "deprecated"}[r.IntN(3)]))
		}
		if r.IntN(4) == 0 {
			has = append(has, fmt.Sprintf(`{"code":"old","valueBoolean":%t}`, r.IntN(2) == 0))
		}
		if r.IntN(2) == 0 {
			has = append(has, fmt.Sprintf(`{"code":"size","valueString":"%d"}`, r.IntN(3)))
		}
		all = append(all, code)
		concepts = append(concepts, fmt.Sprintf(`{"code":%q,"display":"Name %d of %d","property":[%s],"designation":[{"language":"es","value":"Nombre %d"}]}`, code, i, r.IntN(4), strings.Join(has, ","), i))
	}
	system := shapeSystem("1", `"property":[{"code":"status","uri":"http://hl7.org/fhir/concept-properties#status","type":"code"},{"code":"old","uri":"http://hl7.org/fhir/concept-properties#deprecated","type":"boolean"},{"code":"size","type":"string"}],`, strings.Join(concepts, ","))
	pick := func() string { return all[1+r.IntN(len(all)-1)] }
	part := func() string {
		filters := [][3]string{{"concept", "is-a", pick()}, {"concept", "descendent-of", pick()}, {"concept", "is-not-a", pick()}, {"concept", "generalizes", pick()},
			{"parent", "=", pick()}, {"child", "=", pick()}, {"concept", "in", pick() + "," + pick()}, {"concept", "not-in", pick()}, {"size", "=", "1"}, {"size", "exists", "false"},
			{"status", "in", "active,deprecated"}, {"status", "exists", "true"}, {"status", "not-in", "retired"}, {"old", "=", "true"}, {"old", "not-in", "true"}, {"inactive", "=", "false"}}
		f := filters[r.IntN(len(filters))]
		return fmt.Sprintf(`{"system":%q,"filter":[{"property":%q,"op":%q,"value":%q}]}`, shapes, f[0], f[1], f[2])
	}
	dir := t.TempDir()
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("system", system)
	var sets []string
	for i := range 40 {
		compose := `"include":[` + part() + `,` + part() + `],"exclude":[` + part() + `]`
		if i > 0 && r.IntN(3) == 0 {
			compose = fmt.Sprintf(`"include":[%s,{"valueSet":["http://example.org/s%d"]}]`, part(), r.IntN(i))
		}
		sets = append(sets, setOf(fmt.Sprintf("s%d", i), "", compose))
		write(fmt.Sprintf("s%d", i), sets[i])
	}
	loaded.load("fhir", dir, source.Options{})

	sent := []string{"tx-resource", system}
	for _, s := range sets {
		sent = append(sent, "tx-resource", s)
	}
	yes := 0
	same := func(path string, pairs ...string) {
		t.Helper()
		a, x := loaded.ask(path, pairs...)
		b, y := empty.ask(path, append(slices.Clone(pairs), sent...)...)
		for _, o := range []map[string]any{x, y} { // these are never the same
			if e, ok := o["expansion"].(map[string]any); ok {
				delete(e, "identifier")
				delete(e, "timestamp")
				yes += len(codes(o))
			}
		}
		if one, two := fmt.Sprint(a, x), fmt.Sprint(b, y); one != two {
			t.Errorf("%s %q:\nloaded %s\nsent   %s", path, pairs, one, two)
		}
	}
	for i := range sets {
		url := fmt.Sprintf("http://example.org/s%d", i)
		same(expandSet, "url", url, "includeDesignations", "true")
		same(expandSet, "url", url, "filter", "na 1", "displayLanguage", "es", "count", "5")
		for range 4 {
			same(setValidate, "url", url, "system", shapes, "code", all[r.IntN(len(all))], "display", "Name 1 of 1")
		}
	}
	for _, code := range all {
		same(codeSystemValidate, "url", shapes, "code", code)
		same("CodeSystem/$lookup", "system", shapes, "code", code)
		same("CodeSystem/$subsumes", "system", shapes, "codeA", code, "codeB", pick())
	}
	if yes < 100 {
		t.Errorf("only %d codes were listed, so this compared too little", yes)
	}
}

func TestVersionChoices(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	one, two, three := shapeSystem("1.0.0", "", `{"code":"a"},{"code":"b"}`), shapeSystem("1.2.0", "", `{"code":"a"},{"code":"c"}`), shapeSystem("2.0.0", "", `{"code":"a"},{"code":"d"}`)
	include := func(version, more string) string {
		if version != "" {
			version = `"version":"` + version + `",`
		}
		return `{` + version + `"system":"` + shapes + `"` + more + `}`
	}
	expand := func(want, compose string, more ...string) {
		t.Helper()
		w.wantAsk(want, expandSet, append(more, "valueSet", setOf("v", "", compose), "tx-resource", one, "tx-resource", two, "tx-resource", three)...)
	}
	all := func(version string) string { return `"include":[` + include(version, "") + `]` }
	expand("[a d]", all(""))
	expand("[a b]", all("1.0.0"))
	expand("[a c]", all("1.x"))
	expand("[a b]", all("1.0.x"))
	expand("[a d]", all("x"))
	expand("422 incomplete", all("3.x"))
	expand("422 incomplete", all("1.0"))
	expand("[a b]", all(""), "system-version", shapes+"|1.0.0")
	expand("[a c]", all("1.2.0"), "system-version", shapes+"|1.0.0")
	expand("[a b]", all("1.2.0"), "force-system-version", shapes+"|1.0.0")
	expand("[a c]", all("1.2.0"), "check-system-version", shapes+"|1.x")
	expand("422 incomplete", all("2.0.0"), "check-system-version", shapes+"|1.x")
	expand("400 invalid", all(""), "system-version", shapes)
	expand("400 invalid", all(""), "system-version", shapes+"|1.0.0", "system-version", shapes+"|2.0.0")
	expand("[a d]", all(""), "excludeNested", "true")
	// The version in the question must be right, also if another one is forced.
	w.wantAsk("404 not-found", setValidate, "system", shapes, "systemVersion", "9", "code", "a", "force-system-version", shapes+"|1.0.0", "valueSet", setOf("v", "", all("")), "tx-resource", one)

	// A code that is taken out of one version is out of the others, unless the value set has both.
	both := `"include":[` + include("1.0.0", "") + `,` + include("2.0.0", "") + `]`
	a := `,"concept":[{"code":"a"}]`
	expand("[d]", all("2.0.0")+`,"exclude":[`+include("1.0.0", "")+`]`)
	expand("[b a d]", both+`,"exclude":[`+include("1.0.0", a)+`]`)
	// If not all codes of that version are known, nobody can say which ones are out.
	part := strings.Replace(one, "complete", "fragment", 1)
	less := setOf("v", "", all("2.0.0")+`,"exclude":[`+include("1.0.0", "")+`]`)
	w.wantAsk("422 incomplete", setValidate, "system", shapes, "code", "d", "valueSet", less, "tx-resource", part, "tx-resource", three)
	w.wantAsk("422 incomplete", expandSet, "valueSet", less, "tx-resource", part, "tx-resource", three)
	match := func(yes string) string {
		return `,"extension":[{"url":"http://hl7.org/fhir/StructureDefinition/valueset-expansion-parameter","extension":[{"url":"name","valueCode":"versionsMatch"},{"url":"value","valueString":"` + yes + `"}]}]`
	}
	expand("[a d]", all("2.0.0")+`,"exclude":[`+include("1.0.0", "")+`]`+match("false"))
	expand("422 not-supported", both+match("true"))
}

func TestFiltersWithAMeaning(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	uri := "http://hl7.org/fhir/concept-properties#"
	system := shapeSystem("1", `"property":[{"code":"state","uri":"`+uri+`status","type":"code"},{"code":"old","uri":"`+uri+`deprecated","type":"boolean"},{"code":"inactive","uri":"`+uri+`inactive","type":"boolean"}],`,
		`{"code":"good","property":[{"code":"state","valueCode":"active"}]},{"code":"gone","property":[{"code":"state","valueCode":"retired"}]},{"code":"late","property":[{"code":"state","valueCode":"deprecated"}]},`+
			`{"code":"off","property":[{"code":"inactive","valueBoolean":true}]},{"code":"older","property":[{"code":"old","valueBoolean":true}]},{"code":"plain"}`)
	for _, x := range [][4]string{
		{"state", "=", "retired", "[gone]"}, {"state", "in", "active,deprecated", "[good late older]"}, {"state", "not-in", "active", "[gone late off older plain]"},
		{"state", "exists", "true", "[gone good late off older]"}, {"state", "exists", "false", "[plain]"},
		{"inactive", "=", "true", "[gone off]"}, {"inactive", "in", "true,false", "[gone good late off older plain]"}, {"inactive", "not-in", "true", "[good late older plain]"}, {"inactive", "exists", "false", "[]"},
		{"old", "=", "true", "[late older]"}, {"old", "not-in", "true", "[gone good off plain]"}, {"old", "exists", "true", "[gone good late off older plain]"},
		{"deprecated", "=", "true", "[late older]"}, {"inactive", "=", "TRUE", "422 not-supported"}, {"smell", "=", "x", "422 not-supported"},
	} {
		w.wantAsk(x[3], expandSet, "valueSet", setOf("f", "", fmt.Sprintf(`"include":[{"system":%q,"filter":[{"property":%q,"op":%q,"value":%q}]}]`, shapes, x[0], x[1], x[2])), "tx-resource", system)
	}

	// A code system that does not mind capital letters does not mind them in filters either.
	loose := strings.Replace(shapeSystem("1", "", `{"code":"Alpha","concept":[{"code":"Beta"}]}`), `"caseSensitive":true`, `"caseSensitive":false`, 1)
	for _, x := range [][3]string{{"in", "alpha", "[Alpha]"}, {"not-in", "alpha", "[Beta]"}, {"=", "ALPHA", "[Alpha]"}, {"is-a", "alpha", "[Alpha Beta]"}} {
		w.wantAsk(x[2], expandSet, "valueSet", setOf("f", "", fmt.Sprintf(`"include":[{"system":%q,"filter":[{"property":"concept","op":%q,"value":%q}]}]`, shapes, x[0], x[1])), "tx-resource", loose)
	}

	// An extension that changes the meaning, in a filter or anywhere else, and a value set that contains
	// itself, also if that does not matter for this code.
	w.wantAsk("422 not-supported", expandSet, "valueSet", setOf("f", "", `"include":[{"system":"`+shapes+`","filter":[{"property":"concept","op":"is-a","value":"good","modifierExtension":[{"url":"http://example.org/not"}]}]}]`), "tx-resource", system)
	w.wantAsk("422 not-supported", setValidate, "url", "http://example.org/c1", "system", shapes, "code", "good", "tx-resource", system,
		"tx-resource", setOf("c1", "", `"include":[{"system":"`+color+`"},{"valueSet":["http://example.org/c2"]}]`),
		"tx-resource", setOf("c2", "", `"include":[{"system":"`+color+`"}],"exclude":[{"valueSet":["http://example.org/c1"]}]`))

	named := strings.Replace(system, `"code":"plain"`, `"code":"plain","display":"Plain"`, 1)
	w.wantAsk("yes", codeSystemValidate, "url", shapes, "code", "plain", "display", "Fancy", "tx-resource", named)
	w.wantAsk("yes", codeSystemValidate, "url", shapes, "code", "plain", "display", "Fancy", "lenient-display-validation", "true", "tx-resource", named)
	w.wantAsk("no", codeSystemValidate, "url", shapes, "code", "plain", "display", "Fancy", "lenient-display-validation", "false", "tx-resource", named)
	w.wantAsk("yes", codeSystemValidate, "url", shapes, "code", "plain", "display", "plain", "lenient-display-validation", "false", "tx-resource", named)

	// Loading leaves such a code system out, and says so.
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "good.json"), []byte(system), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "changed.json"), []byte(strings.Replace(shapeSystem("2", "", `{"code":"x"}`), `"concept"`, `"modifierExtension":[{"url":"http://example.org/not"}],"concept"`, 1)), 0o600)
	if r := w.load("fhir", dir, source.Options{}); len(r.Versions) != 1 || len(r.Notes) != 1 {
		t.Errorf("loaded %v, notes %v", r.Versions, r.Notes)
	}
}

// A release can keep international and national content in files of their own.
func TestReleaseInSeveralFiles(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	whole := t.TempDir()
	if err := (sample.SNOMED{Concepts: 120, Date: "20260101"}).Write(whole); err != nil {
		t.Fatal(err)
	}
	split, concepts := 0, 0
	err := filepath.Walk(whole, func(name string, info os.FileInfo, err error) error {
		base := filepath.Base(name)
		if err != nil || info.IsDir() || !strings.HasPrefix(base, "sct2_Concept_") && !strings.HasPrefix(base, "sct2_Relationship_") {
			return err
		}
		b, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		lines := strings.SplitAfter(string(b), "\n")
		half := len(lines) / 2
		if strings.HasPrefix(base, "sct2_Concept_") {
			concepts = strings.Count(string(b), "\n") - 1
		}
		split++
		second := filepath.Join(filepath.Dir(name), strings.Replace(base, "_XX1000999_", "_INT_", 1))
		if second == name {
			t.Fatalf("the sample has another name: %s", base)
		}
		if err := os.WriteFile(second, []byte(lines[0]+strings.Join(lines[half:], "")), 0o600); err != nil {
			return err
		}
		return os.WriteFile(name, []byte(strings.Join(lines[:half], "")), 0o600)
	})
	if err != nil || split != 2 {
		t.Fatal(err, split)
	}
	if r := w.load("snomed", whole, source.Options{Complete: true}); r.Versions[0].Concepts != concepts || concepts < 120 {
		t.Errorf("%d concepts, not %d", r.Versions[0].Concepts, concepts)
	}
	w.want("subsumes", "CodeSystem/$subsumes", "system", sct, "codeA", "138875005", "codeB", sample.ID(100, "10"))
}
