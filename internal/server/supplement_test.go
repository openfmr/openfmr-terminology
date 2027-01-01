package server

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openfmr/openfmr-terminology/internal/source"
)

const isGlobal = `"extension":[{"url":"http://hl7.org/fhir/StructureDefinition/codesystem-supplement-global","valueBoolean":true}],`

func supplement(name, version, of, more, concepts string) string {
	return `{"resourceType":"CodeSystem","status":"active","url":"http://example.org/` + name + `","version":"` + version + `","content":"supplement","supplements":"` + of + `",` + more + `"concept":[` + concepts + `]}`
}

// files loads resources.
func (w *world) files(list ...string) {
	w.t.Helper()
	dir := w.t.TempDir()
	for i, s := range list {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", i)), []byte(s), 0o600); err != nil {
			w.t.Fatal(err)
		}
	}
	w.load("fhir", dir, source.Options{})
}

func displays(o map[string]any) string {
	x, _ := o["expansion"].(map[string]any)
	list, _ := x["contains"].([]any)
	var all []string
	for _, c := range list {
		all = append(all, fmt.Sprint(c.(map[string]any)["display"]))
	}
	return strings.Join(all, ",")
}

func TestSupplements(t *testing.T) {
	t.Parallel()
	base := shapeSystem("1", `"language":"en","property":[{"code":"size","type":"string"}],`,
		`{"code":"round","display":"Round","property":[{"code":"size","valueString":"big"}]},{"code":"flat","display":"Flat","designation":[{"language":"de","value":"Flach"}]},{"code":"bent","display":"Bent"}`)
	german := supplement("de", "1", shapes+"|1", isGlobal+`"language":"de",`, `{"code":"round","display":"Rund"},{"code":"flat","designation":[{"language":"de","value":"Eben"}]}`)
	french := supplement("fr", "1", shapes, `"property":[{"code":"size","type":"string"},{"code":"note","type":"string"}],`,
		`{"code":"round","designation":[{"language":"fr","value":"Rond"}],"property":[{"code":"note","valueString":"x"}]},{"code":"flat","property":[{"code":"size","valueString":"big"}]}`)
	french2 := strings.NewReplacer(`"version":"1"`, `"version":"2"`, "Rond", "Ronde").Replace(french)
	old := supplement("old", "1", shapes+"|0", isGlobal, `{"code":"round","designation":[{"language":"it","value":"Tondo"}]}`)
	more := supplement("more", "1", shapes, "", `{"code":"cube","display":"Cube"}`)
	every := setOf("every", "", `"include":[{"system":"`+shapes+`"}]`)
	needing := func(name, url, filter string) string {
		return setOf(name, `"extension":[{"url":"http://hl7.org/fhir/StructureDefinition/valueset-supplement","valueCanonical":"`+url+`"}],`, `"include":[{"system":"`+shapes+`"`+filter+`}]`)
	}
	filter := func(p, op, v string) string {
		return fmt.Sprintf(`,"filter":[{"property":%q,"op":%q,"value":%q}]`, p, op, v)
	}
	sets := []string{every,
		needing("noted", "http://example.org/fr", filter("note", "=", "x")),
		needing("unnoted", "http://example.org/fr", filter("note", "exists", "false")),
		needing("big", "http://example.org/fr|2", filter("size", "=", "big")),
		needing("lost", "http://example.org/nowhere", ""),
		setOf("big1", "", `"include":[{"system":"`+shapes+`"`+filter("size", "=", "big")+`}]`),
		setOf("note1", "", `"include":[{"system":"`+shapes+`"`+filter("note", "=", "x")+`}]`),
		setOf("outer", "", `"include":[{"valueSet":["http://example.org/noted"]}]`),
	}
	all := append([]string{base, german, french, french2, old, more}, sets...)
	var sent []string
	for _, x := range all {
		sent = append(sent, "tx-resource", x)
	}
	for _, how := range []string{"loaded", "sent"} {
		t.Run(how, func(t *testing.T) {
			w := start(t, "")
			w.t = t
			var with []string
			if how == "loaded" {
				w.files(all...)
			} else {
				with = sent
			}
			is := func(want, path string, pairs ...string) map[string]any {
				t.Helper()
				return w.wantAsk(want, path, append(pairs, with...)...)
			}
			shown := func(want, set string, pairs ...string) {
				t.Helper()
				if _, o := w.ask(expandSet, append(append(pairs, "url", "http://example.org/"+set), with...)...); displays(o) != want {
					t.Errorf("%s %q shows %s, not %s: %v", set, pairs, displays(o), want, o)
				}
			}
			const fr = "http://example.org/fr"
			// A global one is used for its version of the code system, after the code system's own names.
			shown("Bent,Flach,Rund", "every", "displayLanguage", "de")
			shown("Bent,Flat,Round", "every", "displayLanguage", "fr")
			shown("Bent,Flat,Ronde", "every", "displayLanguage", "fr", "useSupplement", fr)
			shown("Bent,Flat,Rond", "every", "displayLanguage", "fr", "useSupplement", fr+"|1")
			shown("Bent,Flat,Round", "every", "displayLanguage", "it")
			is("404 not-found", expandSet, "url", "http://example.org/every", "useSupplement", "http://example.org/old")
			is("404 not-found", expandSet, "url", "http://example.org/every", "useSupplement", fr+"|9")
			is("404 not-found", codeSystemValidate, "url", shapes, "code", "round", "useSupplement", "http://example.org/old")
			is("422 incomplete", expandSet, "url", "http://example.org/lost")
			is("422 incomplete", setValidate, "url", "http://example.org/lost", "system", shapes, "code", "round")

			// Searching finds its names.
			is("[round]", expandSet, "url", "http://example.org/every", "filter", "run")
			is("[flat]", expandSet, "url", "http://example.org/every", "filter", "eben")
			is("[]", expandSet, "url", "http://example.org/every", "filter", "rond")
			is("[round]", expandSet, "url", "http://example.org/every", "filter", "rond", "useSupplement", fr)
			is("[]", expandSet, "url", "http://example.org/every", "filter", "cube", "useSupplement", "http://example.org/more")

			// Its properties count where it is used.
			is("[round]", expandSet, "url", "http://example.org/noted")
			is("[round]", expandSet, "url", "http://example.org/outer")
			is("[bent flat]", expandSet, "url", "http://example.org/unnoted")
			is("[flat round]", expandSet, "url", "http://example.org/big")
			is("yes", setValidate, "url", "http://example.org/big", "system", shapes, "code", "flat")
			is("no", setValidate, "url", "http://example.org/big1", "system", shapes, "code", "flat")
			is("[flat round]", expandSet, "url", "http://example.org/big1", "useSupplement", fr)
			is("422 not-supported", expandSet, "url", "http://example.org/note1")

			// Names are right, and a code that only a supplement has is not known.
			strict := []string{"url", shapes, "code", "round", "lenient-display-validation", "false", "display"}
			is("yes", codeSystemValidate, append(slices.Clone(strict), "rund")...)
			is("no", codeSystemValidate, append(slices.Clone(strict), "Tondo")...)
			is("no", codeSystemValidate, append(slices.Clone(strict), "Rond")...)
			is("yes", codeSystemValidate, append(slices.Clone(strict), "Rond", "useSupplement", fr+"|1")...)
			if o := is("yes", codeSystemValidate, "url", shapes, "code", "round", "displayLanguage", "de"); parameter(o, "display") != "Rund" {
				t.Errorf("the display is %v", parameter(o, "display"))
			}
			is("422 incomplete", codeSystemValidate, "url", shapes, "code", "cube")
			is("422 incomplete", setValidate, "url", "http://example.org/every", "system", shapes, "code", "cube")
			is("no", codeSystemValidate, "url", shapes, "code", "cone")
			is("422 not-supported", codeSystemValidate, "url", "http://example.org/de", "code", "round")

			// A right name in another language is mentioned, and wrong only if the question is strict.
			for want, pairs := range map[string][]string{"no": {"lenient-display-validation", "false"}, "yes": nil} {
				o := is(want, codeSystemValidate, append(pairs, "url", shapes, "code", "round", "display", "Round", "displayLanguage", "de")...)
				if parameter(o, "message") == nil {
					t.Errorf("there is no message: %v", o)
				}
				if o := is("yes", codeSystemValidate, append(pairs, "url", shapes, "code", "round", "display", "Rund", "displayLanguage", "de-AT")...); parameter(o, "message") != nil {
					t.Errorf("there is a message: %v", o)
				}
			}

			o := is("<nil>", "CodeSystem/$lookup", "system", shapes, "code", "round", "displayLanguage", "fr", "useSupplement", fr)
			if text := fmt.Sprint(o); parameter(o, "display") != "Ronde" || parameter(o, "used-supplement") != "http://example.org/de|1" ||
				!strings.Contains(text, "http://example.org/fr|2") || !strings.Contains(text, "note") || strings.Contains(text, "Tondo") {
				t.Errorf("$lookup: %v", o)
			}
		})
	}
	w := start(t, "")
	w.wantAsk("422 invalid", codeSystemValidate, "url", shapes, "code", "round", "tx-resource", base, "tx-resource", strings.Replace(german, `"supplements"`, `"x"`, 1))
	w.wantAsk("422 not-supported", "CodeSystem/$subsumes", "system", shapes, "codeA", "round", "codeB", "flat", "tx-resource", base, "useSupplement", "http://example.org/de")
}

// A code system can leave codes for its users to define. It does not list them, but they are right.
func TestReservedCodes(t *testing.T) {
	t.Parallel()
	reserved := func(patterns ...string) string {
		var all []string
		for _, p := range patterns {
			all = append(all, fmt.Sprintf(`{"url":"http://hl7.org/fhir/StructureDefinition/codesystem-reservedCodeSpace","extension":[{"url":"reservedCodeSpace","valueString":%q}]}`, p))
		}
		return shapeSystem("1", `"extension":[`+strings.Join(all, ",")+`],`, `{"code":"ball"},{"code":"Xa"}`)
	}
	listing := func(codes string) string {
		return setOf("x", "", `"include":[{"system":"`+shapes+`","concept":[`+codes+`]}]`)
	}
	w := start(t, "")
	w.files(reserved("X.+", "^Z[0-9]"))
	sent := start(t, "")
	for _, x := range []struct {
		w    *world
		with []string
	}{{w, nil}, {sent, []string{"tx-resource", reserved("X.+", "^Z[0-9]")}}} {
		is := func(want, path string, pairs ...string) map[string]any {
			t.Helper()
			return x.w.wantAsk(want, path, append(pairs, x.with...)...)
		}
		is("422 incomplete", codeSystemValidate, "url", shapes, "code", "X99")
		is("422 incomplete", codeSystemValidate, "url", shapes, "code", "Z9")
		is("yes", codeSystemValidate, "url", shapes, "code", "Xa")
		is("no", codeSystemValidate, "url", shapes, "code", "cube")
		is("422 incomplete", setValidate, "valueSet", listing(`{"code":"ball"}`), "system", shapes, "code", "X99")
		is("[Xa ball]", expandSet, "valueSet", listing(`{"code":"ball"},{"code":"Xa"},{"code":"cube"}`))
		is("422 incomplete", expandSet, "valueSet", listing(`{"code":"ball"},{"code":"X99"}`))
		if o := is("[Xa ball]", expandSet, "valueSet", setOf("y", "", `"include":[{"system":"`+shapes+`"}]`)); !strings.Contains(fmt.Sprint(o), "valueset-unclosed") {
			t.Errorf("it does not say that there can be more codes: %v", o)
		}
	}
	// If nobody can say how these codes start, no code is certainly wrong.
	for _, pattern := range []string{"(X|Z).+", "(?i)x.+", "("} {
		sent.wantAsk("422 incomplete", codeSystemValidate, "url", shapes, "code", "x99", "tx-resource", reserved(pattern))
	}
	// A list that leaves out a code that only a supplement has would be silently wrong.
	sent.wantAsk("422 incomplete", expandSet, "valueSet", listing(`{"code":"ball"},{"code":"cube"}`), "tx-resource", shapeSystem("1", "", `{"code":"ball"}`),
		"tx-resource", supplement("more", "1", shapes, "", `{"code":"cube"}`))
}

// Random supplements are compared with a slow calculation, in which their facts are simply added to the
// code system.
func TestRandomSupplements(t *testing.T) {
	t.Parallel()
	seed := rand.Uint64()
	r := rand.New(rand.NewPCG(seed, 1))
	defer func() {
		if t.Failed() {
			t.Logf("seed %d", seed)
		}
	}()
	w := start(t, "")
	words := []string{"alma", "bor", "cica", "dal"}
	for round := range 6 {
		minds := round%2 == 0
		url := fmt.Sprintf("http://example.org/r%d", round)
		names, values := map[string][]string{}, map[string][]string{}
		facts := func(code, shown string) string {
			var n, p []string
			for range r.IntN(3) {
				text := words[r.IntN(4)] + " " + words[r.IntN(4)]
				names[code] = append(names[code], text)
				n = append(n, fmt.Sprintf(`{"language":"hu","value":%q}`, text))
			}
			if r.IntN(2) == 0 {
				v := fmt.Sprint(r.IntN(3))
				values[code] = append(values[code], v)
				p = append(p, fmt.Sprintf(`{"code":"size","valueString":%q}`, v))
			}
			return fmt.Sprintf(`{"code":%q,"designation":[%s],"property":[%s]}`, shown, strings.Join(n, ","), strings.Join(p, ","))
		}
		var all, base, one, two []string
		for i := range 30 {
			code := fmt.Sprintf("c%02d", i)
			all = append(all, code)
			base = append(base, facts(code, code))
			for _, list := range []*[]string{&one, &two} {
				if r.IntN(2) == 0 {
					continue
				}
				shown := code
				if r.IntN(3) == 0 {
					shown = strings.ToUpper(code)
				}
				if shown != code && minds { // then it is about a code that is not there
					*list = append(*list, fmt.Sprintf(`{"code":%q,"designation":[{"value":"alma bor"}],"property":[{"code":"size","valueString":"1"}]}`, shown))
				} else {
					*list = append(*list, facts(code, shown))
				}
			}
		}
		system := strings.NewReplacer(shapes, url, `"caseSensitive":true`, fmt.Sprintf(`"caseSensitive":%t`, minds)).Replace(shapeSystem("1", `"property":[{"code":"size","type":"string"}],`, strings.Join(base, ",")))
		const size = `"property":[{"code":"size","type":"string"}],`
		loaded, sent := supplement(fmt.Sprintf("one%d", round), "1", url, isGlobal+size, strings.Join(one, ",")), supplement("two", "1", url, size, strings.Join(two, ","))
		w.files(system, loaded)
		check := func(compose, typed string, fits func(code string) bool) {
			t.Helper()
			set := setOf("x", "", compose)
			var want []string
			for _, code := range all {
				if fits(code) {
					want = append(want, code)
				}
			}
			pairs := []string{"valueSet", set, "tx-resource", sent, "useSupplement", "http://example.org/two"}
			ask := slices.Clone(pairs)
			if typed != "" {
				ask = append(ask, "filter", typed)
			}
			_, o := w.ask(expandSet, ask...)
			if got := codes(o); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
				t.Errorf("round %d, %s %q: %v, not %v", round, compose, typed, got, want)
			}
			if typed == "" {
				for range 4 {
					code := all[r.IntN(len(all))]
					w.wantAsk(map[bool]string{true: "yes", false: "no"}[fits(code)], setValidate, append(slices.Clone(pairs), "system", url, "code", code)...)
				}
			}
		}
		part := func(op, v string) string {
			return fmt.Sprintf(`"include":[{"system":%q,"filter":[{"property":"size","op":%q,"value":%q}]}]`, url, op, v)
		}
		check(part("=", "1"), "", func(c string) bool { return slices.Contains(values[c], "1") })
		check(part("in", "0,2"), "", func(c string) bool { return slices.Contains(values[c], "0") || slices.Contains(values[c], "2") })
		check(part("not-in", "0,2"), "", func(c string) bool { return !slices.Contains(values[c], "0") && !slices.Contains(values[c], "2") })
		check(part("exists", "false"), "", func(c string) bool { return len(values[c]) == 0 })
		for range 4 {
			a, b := words[r.IntN(4)], words[r.IntN(4)]
			check(`"include":[{"system":"`+url+`"}]`, a[:2]+" "+b, func(c string) bool {
				return slices.ContainsFunc(names[c], func(n string) bool { return strings.Contains(n, a) && strings.Contains(n, b) })
			})
		}
	}
}
