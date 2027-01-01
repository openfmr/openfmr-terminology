package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// issues makes the issues of an answer or a refusal short: severity, code, kind and place.
func issues(t *testing.T, o map[string]any) string {
	t.Helper()
	outcome := o
	if o["resourceType"] == "Parameters" {
		outcome = nil
		for _, p := range o["parameter"].([]any) {
			if p := p.(map[string]any); p["name"] == "issues" {
				outcome = p["resource"].(map[string]any)
			}
		}
	}
	list, _ := outcome["issue"].([]any)
	var all []string
	for _, x := range list {
		x := x.(map[string]any)
		details := x["details"].(map[string]any)
		if details["text"] == "" {
			t.Errorf("an issue has no text: %v", x)
		}
		kind, place := "-", "-"
		if c, ok := details["coding"].([]any); ok {
			kind = fmt.Sprint(c[0].(map[string]any)["code"])
		}
		if e, ok := x["expression"].([]any); ok {
			place = fmt.Sprint(e[0])
		}
		all = append(all, fmt.Sprint(x["severity"], " ", x["code"], " ", kind, " ", place))
	}
	return strings.Join(all, ", ")
}

func TestReasons(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	shape := shapeSystem("1", "", `{"code":"ball","display":"Ball"},{"code":"flat","property":[{"code":"notSelectable","valueBoolean":true}]}`)
	balls := setOf("balls", "", `"include":[{"system":"`+shapes+`","concept":[{"code":"ball"}]}]`)
	w.files(shape, balls, setOf("odd", "", `"include":[{"system":"`+shapes+`","filter":[{"property":"concept","op":"regex","value":"b.*"}]}]`))
	const set = "http://example.org/balls"
	coding := func(system, code, display string) string {
		return fmt.Sprintf(`{"system":%q,"code":%q,"display":%q}`, system, code, display)
	}
	body := func(kind, value string, more ...string) string {
		list := []string{fmt.Sprintf(`{"name":"url","valueUri":%q}`, set), fmt.Sprintf(`{"name":%q,"value%s":%s}`, kind, strings.ToUpper(kind[:1])+kind[1:], value)}
		return `{"resourceType":"Parameters","parameter":[` + strings.Join(append(list, more...), ",") + `]}`
	}
	const strict = `{"name":"lenient-display-validation","valueBoolean":false}`
	concept := `{"coding":[` + coding(shapes, "flat", "") + `,` + coding(shapes, "cube", "") + `],"text":"x"}`
	for _, x := range []struct{ body, short, issues string }{
		{body("coding", coding(shapes, "ball", "Ball")), "yes", ""},
		{body("coding", coding(shapes, "ball", "Cube")), "yes", "warning invalid invalid-display Coding.display"},
		{body("coding", coding(shapes, "ball", "Cube"), strict), "no", "error invalid invalid-display Coding.display"},
		{body("coding", coding(shapes, "flat", "")), "no", "error code-invalid not-in-vs Coding.code"},
		{body("coding", coding(shapes, "cube", "")), "no", "error code-invalid not-in-vs Coding.code, error code-invalid invalid-code Coding.code"},
		{body("coding", coding("http://example.org/other", "x", "")), "no", "error code-invalid not-in-vs Coding.code"},
		{body("codeableConcept", concept), "no", "error code-invalid not-in-vs CodeableConcept.coding[0].code, error code-invalid not-in-vs CodeableConcept.coding[1].code, error code-invalid invalid-code CodeableConcept.coding[1].code"},
		{body("codeableConcept", strings.Replace(concept, "cube", "ball", 1)), "yes", ""},
	} {
		status, o := w.post(setValidate, x.body)
		if got := short(status, o); got != x.short || issues(t, o) != x.issues {
			t.Errorf("%s: %s with %q, not %s with %q", x.body, got, issues(t, o), x.short, x.issues)
		}
		if strings.Contains(x.body, "codeableConcept") != strings.Contains(fmt.Sprint(o), "codeableConcept") {
			t.Errorf("the CodeableConcept is not in the answer, or should not be: %v", o)
		}
	}
	// What is known about the code is also there if it is not in the value set.
	o := w.want("no", setValidate, "url", set, "system", shapes, "code", "flat")
	if parameter(o, "code") != "flat" || parameter(o, "system") != shapes || parameter(o, "version") != "1" || parameter(o, "message") == nil {
		t.Errorf("something is missing: %v", o)
	}
	if got := issues(t, o); got != "error code-invalid not-in-vs code" {
		t.Error(got)
	}
	if o := w.want("no", codeSystemValidate, "url", shapes, "code", "flat", "abstract", "false"); issues(t, o) != "error business-rule code-rule code" {
		t.Error(issues(t, o))
	}

	// The engine takes a "no" with these codes for "not known".
	for _, code := range []string{"ball", "flat", "cube"} {
		for _, path := range []string{codeSystemValidate, setValidate} {
			for _, abstract := range []string{"true", "false"} {
				address, system := shapes, "display"
				pairs := []string{"code", code, "abstract", abstract, "lenient-display-validation", "false", "display", "Wrong"}
				if path == setValidate {
					address, system = set, "system"
					pairs = append(pairs, system, shapes)
				}
				status, o := w.get(path, append(pairs, "url", address)...)
				text, err := json.Marshal(o)
				if err != nil {
					t.Fatal(err)
				}
				if status != 200 || parameter(o, "result") != false || strings.Contains(string(text), `"not-found"`) || strings.Contains(string(text), `"not-supported"`) {
					t.Errorf("%s %s: %d %s", path, code, status, text)
				}
			}
		}
	}

	// Refusals. None of them repeats the code.
	for want, pairs := range map[string][]string{
		"error not-found not-found -":      {codeSystemValidate, "url", "http://example.org/other", "code", "secret"},
		"error invalid invalid-data -":     {codeSystemValidate, "url", shapes, "code", "secret", "abstract", "maybe"},
		"error not-supported vs-invalid -": {setValidate, "url", "http://example.org/odd", "system", shapes, "code", "ball"},
		"error not-supported - -":          {codeSystemValidate, "url", shapes, "code", "secret", "what", "x"},
		"error incomplete version-error -": {codeSystemValidate, "url", shapes, "code", "ball", "check-system-version", shapes + "|2"},
	} {
		_, o := w.get(pairs[0], pairs[1:]...)
		if got := issues(t, o); got != want || strings.Contains(fmt.Sprint(o), "secret") {
			t.Errorf("%q: %s, not %s: %v", pairs, got, want, o)
		}
	}
}

func TestFormOfLists(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	w.files(shapeSystem("1", "", `{"code":"ball","display":"Ball"}`), shapeSystem("2", "", `{"code":"ball"}`),
		`{"resourceType":"ValueSet","status":"draft","experimental":true,"name":"Balls","url":"http://example.org/balls","compose":{"include":[{"system":"`+shapes+`","version":"1"}]}}`,
		setOf("both", "", `"include":[{"system":"`+shapes+`","version":"1"},{"system":"`+shapes+`","version":"2"}]`))
	_, o := w.get(expandSet, "url", "http://example.org/balls", "count", "5", "activeOnly", "false", "filter", "bal", "displayLanguage", "de")
	x := o["expansion"].(map[string]any)
	got, err := json.Marshal([]any{o["name"], o["status"], o["experimental"], x["parameter"], x["contains"]})
	if err != nil {
		t.Fatal(err)
	}
	want := `["Balls","draft",true,[{"name":"activeOnly","valueBoolean":false},{"name":"count","valueInteger":5},{"name":"displayLanguage","valueCode":"de"},{"name":"filter","valueString":"bal"},` +
		`{"name":"used-codesystem","valueUri":"` + shapes + `|1"}],[{"code":"ball","display":"Ball","system":"` + shapes + `"}]]`
	if string(got) != want {
		t.Errorf("%s\nnot %s", got, want)
	}
	// With two versions, each code says which one it is from.
	_, o = w.get(expandSet, "url", "http://example.org/both")
	if s := fmt.Sprint(o["expansion"].(map[string]any)["contains"]); !strings.Contains(s, "version:1") || !strings.Contains(s, "version:2") {
		t.Error(s)
	}
}
