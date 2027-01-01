package fhirxml

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func value(t *testing.T, s string) (v any) {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	return v
}

const ns = ` xmlns="http://hl7.org/fhir"`

func TestBothWays(t *testing.T) {
	t.Parallel()
	spaced := func(x string) string {
		if strings.Contains(x, "<div") { // where spaces are a part of the text
			return x
		}
		return strings.ReplaceAll(x, "><", ">\n<")
	}
	for x, j := range map[string]string{
		// Lists of one, numbers as they were written, and booleans.
		`<CodeSystem` + ns + `><id value="a"/><status value="active"/><caseSensitive value="false"/><count value="2"/><concept><code value="1"/><property><code value="w"/><valueDecimal value="1.50"/></property></concept></CodeSystem>`: `{"resourceType":"CodeSystem","id":"a","status":"active","caseSensitive":false,"count":2,"concept":[{"code":"1","property":[{"code":"w","valueDecimal":1.50}]}]}`,
		// What is added to simple values, and places in a list without a value.
		`<Patient` + ns + `><name><given id="g" value="A"/><given><extension url="http://example.org/x"><valueCode value="u"/></extension></given><given value="C"/></name></Patient>`:                                                                 `{"resourceType":"Patient","name":[{"given":["A",null,"C"],"_given":[{"id":"g"},{"extension":[{"url":"http://example.org/x","valueCode":"u"}]},null]}]}`,
		`<Patient` + ns + `><birthDate><extension url="x"><valueString value="y"/></extension></birthDate></Patient>`:                                                                                                                                  `{"resourceType":"Patient","_birthDate":{"extension":[{"url":"x","valueString":"y"}]}}`,
		`<Parameters` + ns + `><parameter id="p"><name value="a"/><resource><ValueSet><url value="u"/></ValueSet></resource></parameter><parameter><name value="b"/><part><name value="c"/><valueInteger value="-3"/></part></parameter></Parameters>`: `{"resourceType":"Parameters","parameter":[{"id":"p","name":"a","resource":{"resourceType":"ValueSet","url":"u"}},{"name":"b","part":[{"name":"c","valueInteger":-3}]}]}`,
		`<Basic` + ns + `><language value="&lt;&quot;&amp;ü&#x9;&#xA; "/></Basic>`:                                                                                                                                                                     `{"resourceType":"Basic","language":"<\"&ü\t\n "}`,
		`<Basic` + ns + `><text><status value="generated"/><div xmlns="http://www.w3.org/1999/xhtml">a <b>b</b> &amp; c<br/></div></text></Basic>`:                                                                                                     `{"resourceType":"Basic","text":{"status":"generated","div":"<div xmlns=\"http://www.w3.org/1999/xhtml\">a <b>b</b> &amp; c<br/></div>"}}`,
	} {
		got, err := ToJSON([]byte("\uFEFF<?xml version=\"1.0\" encoding=\"UTF-8\"?><!-- a note -->\n" + spaced(x) + "\n<!-- end -->"))
		if err != nil || !reflect.DeepEqual(value(t, string(got)), value(t, j)) {
			t.Errorf("%v\n got %s\nwant %s", err, got, j)
		}
		b, err := FromJSON([]byte(j))
		_, s, _ := bytes.Cut(b, []byte("?>\n"))
		if s := strings.ReplaceAll(string(s), "&#34;", "&quot;"); err != nil || s != x {
			t.Errorf("%v\n got %s\nwant %s", err, s, x)
		}
	}
	// The order of elements is the one of FHIR, whatever JSON has.
	b, _ := FromJSON([]byte(`{"url":"u","id":"i","resourceType":"ValueSet","status":"draft"}`))
	if !strings.Contains(string(b), `<id value="i"/><url value="u"/><status value="draft"/>`) {
		t.Errorf("%s", b)
	}
	// Another name for the namespace means the same.
	if b, err := ToJSON([]byte(`<f:Basic xmlns:f="http://hl7.org/fhir"><f:id value="1"/></f:Basic>`)); err != nil || string(b) != `{"id":"1","resourceType":"Basic"}` {
		t.Errorf("%v %s", err, b)
	}
}

// Nothing is left out without saying so.
func TestRefused(t *testing.T) {
	t.Parallel()
	deep := strings.Repeat(`<extension url="x">`, 2000) + strings.Repeat(`</extension>`, 2000)
	for in, want := range map[string]string{
		``:                            "not valid XML",
		`<`:                           "not valid XML",
		`abc`:                         "not valid XML",
		`<Basic` + ns + `>`:           "not valid XML",
		`<Basic` + ns + `></Patient>`: "not valid XML",
		"<Basic" + ns + "><id value=\"\xff\"/></Basic>": "not UTF-8",
		`<Basic/>`:            "a resource that FHIR R4 does not have",
		`<Secret` + ns + `/>`: "a resource that FHIR R4 does not have",
		`<Coding` + ns + `/>`: "a resource that FHIR R4 does not have",
		`<!DOCTYPE Basic [<!ENTITY a "b">]><Basic` + ns + `/>`:                "document type",
		`<Basic` + ns + `><id value="&secret;"/></Basic>`:                     "not valid XML",
		`<Basic` + ns + `/><Basic` + ns + `/>`:                                "after the resource",
		`<Basic` + ns + `/>secret`:                                            "after the resource",
		`<Basic` + ns + `><secret value="1"/></Basic>`:                        "Basic has an element that FHIR R4",
		`<Basic` + ns + ` secret="1"/>`:                                       "Basic has an attribute",
		`<Basic` + ns + ` id="1"/>`:                                           "Basic has an attribute",
		`<Basic` + ns + `>secret</Basic>`:                                     "Basic has text",
		`<Basic` + ns + `><?secret?></Basic>`:                                 "does not allow",
		`<Basic` + ns + `><id>secret</id></Basic>`:                            "id has text",
		`<Basic` + ns + `><id/></Basic>`:                                      "id has no value",
		`<Basic` + ns + `><id value="1" secret="2"/></Basic>`:                 "id has an attribute",
		`<Basic` + ns + `><id value="1"/><id value="2"/></Basic>`:             "id more than once",
		`<Basic` + ns + `><id xmlns="http://example.org" value="1"/></Basic>`: "wrong namespace",
		`<Basic` + ns + `><extension><url value="x"/></extension></Basic>`:    "extension has an element",
		`<CodeSystem` + ns + `><caseSensitive value="TRUE"/></CodeSystem>`:    "true or false",
		`<CodeSystem` + ns + `><count value="secret"/></CodeSystem>`:          "must be a number",
		`<CodeSystem` + ns + `><count value="true"/></CodeSystem>`:            "must be a number",
		`<CodeSystem` + ns + `><count value="1 "/></CodeSystem>`:              "must be a number",
		`<CodeSystem` + ns + `><count value=" 1"/></CodeSystem>`:              "must be a number",
		`<Basic` + ns + `><contained/></Basic>`:                               "contained is empty",
		`<Basic` + ns + `><contained>secret</contained></Basic>`:              "contained has text",
		`<Basic` + ns + `><contained id="1"><Basic/></contained></Basic>`:     "contained has an attribute",
		`<Basic` + ns + `><contained><Basic/><Basic/></contained></Basic>`:    "more than one resource",
		`<Basic` + ns + `><text><div>a</div></text></Basic>`:                  "wrong namespace",
		`<Basic` + ns + `>` + deep + `</Basic>`:                               "too deep",
		`<Basic` + ns + `><text><div xmlns="http://www.w3.org/1999/xhtml">`:   "not valid XML",
	} {
		got, err := ToJSON([]byte(in))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.90s: %v, not %q: %.80s", in, err, want, got)
		} else if strings.Contains(strings.ToLower(err.Error()), "secret") {
			t.Errorf("the message has a part of the question: %v", err)
		}
	}
	div := func(s string) string {
		b, _ := json.Marshal(s)
		return `{"resourceType":"Basic","text":{"div":` + string(b) + `}}`
	}
	const h = `<div xmlns="http://www.w3.org/1999/xhtml">`
	for in, want := range map[string]string{
		`[`:                                   "not valid JSON",
		`{}`:                                  "a resource that FHIR R4 does not have",
		`{"resourceType":"Nope"}`:             "a resource that FHIR R4 does not have",
		`{"resourceType":"Basic","secret":1}`: "Basic has something",
		`{"resourceType":"Basic","_code":{}}`: "Basic has something",
		`{"resourceType":"Basic","code":{"resourceType":"x"}}`:            "code has something",
		`{"resourceType":"Basic","extension":[{"url":"x","_url":{}}]}`:    "extension has something",
		`{"resourceType":"Basic","identifier":{}}`:                        "must be a list",
		`{"resourceType":"Patient","name":[{"given":["a"],"_given":{}}]}`: "must be a list",
		`{"resourceType":"Basic","identifier":["secret"]}`:                "not an object",
		`{"resourceType":"Basic","id":{"secret":1}}`:                      "not simple",
		`{"resourceType":"Basic","id":["secret"]}`:                        "not simple",
		`{"resourceType":"Basic","id":"1","_id":"secret"}`:                "not an object",
		`{"resourceType":"Basic","id":"\u0001"}`:                          "a character that XML does not allow",
		`{"resourceType":"Basic","contained":[{}]}`:                       "a resource that FHIR R4 does not have",
		div("secret"):                    "not valid XHTML",
		div("secret" + h + "</div>"):     "not valid XHTML",
		div(h + "</div>secret"):          "not valid XHTML",
		div(h + "</div>" + h + "</div>"): "not valid XHTML",
		div(h + "<b></div>"):             "not valid XHTML",
		div(h):                           "not valid XHTML",
		div("<div>a</div>"):              "not valid XHTML",
		div(h + "<?x?></div>"):           "not valid XHTML",
	} {
		got, err := FromJSON([]byte(in))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, not %q: %s", in, err, want, got)
		} else if strings.Contains(strings.ToLower(err.Error()), "secret") {
			t.Errorf("the message has a part of the answer: %v", err)
		}
	}
}
