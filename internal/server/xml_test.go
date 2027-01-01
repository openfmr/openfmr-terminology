package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openfmr/openfmr-terminology/internal/fhirxml"
	"github.com/openfmr/openfmr-terminology/internal/source"
)

func TestXML(t *testing.T) {
	t.Parallel()
	w := start(t, "")
	w.others()
	const (
		js, xm = "application/fhir+json; charset=utf-8", "application/fhir+xml; charset=utf-8"
	)
	question := func(code string) string {
		return `<Parameters xmlns="http://hl7.org/fhir"><parameter><name value="url"/><valueUri value="` + color + `"/></parameter><parameter><name value="code"/><valueCode value="` + code + `"/></parameter></Parameters>`
	}
	ask := func(method, query, body, kind, accept string) (int, string, map[string]any) {
		t.Helper()
		r, _ := http.NewRequest(method, w.url+query, strings.NewReader(body))
		r.Header.Set("Content-Type", kind)
		if accept != "" {
			r.Header.Set("Accept", accept)
		}
		a, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Body.Close()
		b, _ := io.ReadAll(a.Body)
		if kind = a.Header.Get("Content-Type"); kind == xm {
			if b, err = fhirxml.ToJSON(b); err != nil {
				t.Fatal(err)
			}
		}
		var o map[string]any
		if err := json.Unmarshal(b, &o); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
		return a.StatusCode, kind, o
	}

	get := codeSystemValidate + "?url=" + url.QueryEscape(color) + "&code=pink"
	for _, x := range []struct{ query, accept, kind, want string }{
		{"", "", js, "no"},
		{"", "*/*", js, "no"},
		{"", "application/fhir+xml", xm, "no"},
		{"", "text/xml", xm, "no"},
		{"", "Application/XML; charset=utf-8", xm, "no"},
		{"", "application/fhir+xml;q=0.5, application/fhir+json", js, "no"},
		{"", "application/fhir+json;q=0.5, application/fhir+xml;q=0.9", xm, "no"},
		{"", "application/fhir+xml;q=0, */*;q=0.1", js, "no"},
		{"", "application/fhir+xml, application/fhir+json", xm, "no"},
		{"", "application/fhir+json, application/fhir+xml", js, "no"},
		{"", "application/fhir+json;q=0", js, "406 not-supported"},
		{"", "text/html, application/xhtml+xml", js, "406 not-supported"},
		{"&_format=xml", "application/fhir+json", xm, "no"},
		{"&_format=application/fhir%2Bxml", "", xm, "no"},
		{"&_format=application/fhir+xml", "", xm, "no"}, // the + was not escaped
		{"&_format=json", "application/fhir+xml", js, "no"},
		{"&_format=html/xml", "", js, "406 not-supported"},
		{"&_format=xml&other=1", "", xm, "422 not-supported"},
	} {
		s, kind, o := ask("GET", get+x.query, "", "", x.accept)
		if short(s, o) != x.want || kind != x.kind {
			t.Errorf("%s %s: %s as %s", x.query, x.accept, short(s, o), kind)
		}
	}

	// A question in XML is answered in XML, if nothing else is asked for.
	for _, kind := range []string{"application/fhir+xml", "application/xml; charset=UTF-8", "text/xml"} {
		if s, k, o := ask("POST", codeSystemValidate, question("pink"), kind, "*/*"); short(s, o) != "no" || k != xm {
			t.Errorf("%s: %s as %s", kind, short(s, o), k)
		}
	}
	if s, k, o := ask("POST", codeSystemValidate, question("pink"), "text/xml", "application/json"); short(s, o) != "no" || k != js {
		t.Errorf("%s as %s", short(s, o), k)
	}
	if s, k, o := ask("POST", codeSystemValidate, `<Parameters`, "text/xml", ""); short(s, o) != "400 invalid" || k != xm {
		t.Errorf("%s as %s", short(s, o), k)
	}
	if s, _, o := ask("POST", codeSystemValidate, strings.Replace(question("pink"), "valueUri", "valueNone", 1), "text/xml", ""); short(s, o) != "400 invalid" {
		t.Errorf("%s", short(s, o))
	}
	if s, k, o := ask("GET", "nothing", "", "", "application/fhir+xml"); short(s, o) != "404 not-supported" || k != xm {
		t.Errorf("%s as %s", short(s, o), k)
	}
	if s, k, o := ask("GET", "metadata", "", "", "application/fhir+xml"); s != 200 || k != xm || o["resourceType"] != "CapabilityStatement" || len(o["format"].([]any)) != 2 {
		t.Errorf("%d %s %v", s, k, o)
	}

	// A resource from another version of FHIR can't be written as XML of R4, and that is said.
	w.sets(`"url":"http://example.org/new","versionAlgorithmString":"semver","compose":{"include":[{"system":"` + color + `"}]}`)
	const find = "ValueSet?url=http://example.org/new"
	if s, k, o := ask("GET", find, "", "", "application/fhir+xml"); short(s, o) != "406 not-supported" || k != js {
		t.Errorf("%s as %s", short(s, o), k)
	}
	if s, _, o := ask("GET", find, "", "", ""); s != 200 || len(o["entry"].([]any)) != 1 {
		t.Errorf("%d %v", s, o)
	}
}

// The same resources in XML give the same content.
func TestLoadXML(t *testing.T) {
	t.Parallel()
	const colors = `{"resourceType":"CodeSystem","url":"http://example.org/c","version":"1","status":"active","content":"complete","hierarchyMeaning":"is-a","concept":[{"code":"a","display":"A & B","concept":[{"code":"b","property":[{"code":"inactive","valueBoolean":true}]}]}],"property":[{"code":"inactive","type":"boolean"}]}`
	x, err := fhirxml.FromJSON([]byte(colors))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	put := func(name string, b []byte) { _ = os.WriteFile(filepath.Join(dir, name), b, 0o600) }
	one := start(t, "")
	put("c.xml", x)
	one.load("fhir", dir, source.Options{})
	two := start(t, "")
	put("c.json", []byte(colors))
	if r := two.load("fhir", dir, source.Options{}); len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "1 XML files were left out") {
		t.Errorf("%v", r.Notes)
	}
	for _, code := range []string{"a", "b", "c"} {
		s1, a := one.get("CodeSystem/$lookup", "system", "http://example.org/c", "code", code)
		s2, b := two.get("CodeSystem/$lookup", "system", "http://example.org/c", "code", code)
		x, _ := json.Marshal(a)
		y, _ := json.Marshal(b)
		if s1 != s2 || string(x) != string(y) || code != "c" && s1 != 200 {
			t.Errorf("%s: %d %s\n%d %s", code, s1, x, s2, y)
		}
	}
}
