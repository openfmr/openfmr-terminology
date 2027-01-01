package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/openfmr/openfmr-terminology/internal/answer"
	"github.com/openfmr/openfmr-terminology/internal/fhirxml"
)

func bad(text string) error {
	return &answer.Problem{Status: 400, Code: "invalid", Text: text, Kind: "invalid-data"}
}

type coding struct {
	System, Version, Code, Display string
	place                          string // where it is in the question, such as "Coding.", or ""
}

// params are the parameters of a request. All that a handler does not ask for are refused, because
// ignoring one could make the answer wrong.
type params struct {
	id      string
	values  map[string][]string
	codings map[string][]coding // of coding and codeableConcept
	used    map[string]bool
	address *url.URL
	concept json.RawMessage   // the CodeableConcept, as it was sent
	sent    []json.RawMessage // definitions that are only for this question
	set     string            // the address of the value set among them that the question is about
}

func read(w http.ResponseWriter, r *http.Request) (params, error) {
	p := params{id: r.PathValue("id"), codings: map[string][]coding{}, used: map[string]bool{}, address: r.URL}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return p, bad("the address is not valid")
	}
	p.values = query
	if r.Method != "POST" {
		return p, nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			return p, &answer.Problem{Status: 422, Code: "too-long", Text: "the request is too large"}
		}
		return p, bad("the request could not be read")
	}
	switch kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind {
	case "application/x-www-form-urlencoded":
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return p, bad("the form is not valid")
		}
		for name, v := range form {
			p.values[name] = append(p.values[name], v...)
		}
		return p, nil
	case "application/fhir+json", "application/json":
	case "application/fhir+xml", "application/xml", "text/xml":
		if body, err = fhirxml.ToJSON(body); err != nil {
			return p, bad("the XML can't be used: " + err.Error())
		}
	default:
		return p, bad("send a Parameters resource as application/fhir+json or application/fhir+xml")
	}
	var in struct {
		ResourceType string
		Parameter    []map[string]json.RawMessage
	}
	if json.Unmarshal(body, &in) != nil || in.ResourceType != "Parameters" {
		return p, bad("send a Parameters resource")
	}
	var set json.RawMessage
	for _, one := range in.Parameter {
		var name string
		if json.Unmarshal(one["name"], &name) != nil || name == "" {
			return p, bad("a parameter has no name")
		}
		found := false
		for key, raw := range one {
			switch {
			case key == "name" || key == "id":
				continue
			case key == "valueCoding":
				var c coding
				if json.Unmarshal(raw, &c) != nil {
					return p, bad("a Coding is not valid")
				}
				p.codings[name] = append(p.codings[name], c)
			case key == "valueCodeableConcept":
				var c struct{ Coding []coding }
				if json.Unmarshal(raw, &c) != nil || len(c.Coding) == 0 {
					return p, bad("a CodeableConcept has no code")
				}
				p.codings[name] = append(p.codings[name], c.Coding...)
				if name == "codeableConcept" {
					p.concept = raw
				}
			case key == "resource" && name == "tx-resource":
				p.sent = append(p.sent, raw)
			case key == "resource" && name == "valueSet" && set == nil:
				set = raw
			case strings.HasPrefix(key, "value"):
				var s string
				if json.Unmarshal(raw, &s) != nil {
					s = string(raw) // a number or boolean
				}
				p.values[name] = append(p.values[name], s)
			default:
				return p, &answer.Problem{Status: 422, Code: "not-supported", Text: "a parameter has something other than a value, which is not supported yet"}
			}
			found = true
		}
		if !found {
			return p, bad("a parameter has no value")
		}
	}
	return p, p.definitions(set)
}

// definitions makes set, the value set that the question is about, one of those that were sent.
func (p *params) definitions(set json.RawMessage) error {
	type head struct{ ResourceType, URL, Version string }
	read := func(b json.RawMessage) (h head, err error) {
		if json.Unmarshal(b, &h) != nil {
			err = bad("a resource is not valid")
		}
		return
	}
	var own head
	if set != nil {
		var err error
		if own, err = read(set); err != nil {
			return err
		}
		if own.ResourceType != "ValueSet" {
			return bad("valueSet must be a ValueSet")
		}
		if own.URL == "" { // it needs no address, but everything here is found by one
			var o map[string]json.RawMessage
			if err := json.Unmarshal(set, &o); err != nil {
				return err
			}
			own.URL = "urn:uuid:" + uuid()
			o["url"] = json.RawMessage(strconv.Quote(own.URL))
			if set, err = json.Marshal(o); err != nil {
				return err
			}
		}
		p.set = strings.TrimSuffix(own.URL+"|"+own.Version, "|")
	}
	seen := map[head]string{}
	var list []json.RawMessage
	for _, b := range p.sent {
		h, err := read(b)
		if err != nil {
			return err
		}
		// Some send the same one twice. If they are not the same, nobody knows which one is meant.
		if before, twice := seen[h]; twice && before == string(b) || h == own && set != nil {
			continue
		}
		seen[h] = string(b)
		list = append(list, b)
	}
	if set != nil {
		list = append(list, set)
	}
	p.sent = list
	return nil
}

// valueSet returns which value set the question is about.
func (p params) valueSet() (address, version string, err error) {
	if err = p.all(map[string]*string{"url": &address, "valueSetVersion": &version}); err != nil {
		return
	}
	p.used["valueSet"] = true
	switch {
	case p.set != "" && (address != "" && address != p.set && !strings.HasPrefix(p.set, address+"|") || version != "" && !strings.HasSuffix(p.set, "|"+version)):
		err = bad("url and valueSet are two different value sets")
	case p.set != "":
		address, version = p.set, ""
	case address == "":
		err = bad("name the value set with url")
	}
	return
}

func (p params) format(w http.ResponseWriter, r *http.Request) error {
	f, err := p.one("_format")
	if err != nil {
		return err
	}
	xml, ok := wantsXML(f, r)
	if !ok {
		return &answer.Problem{Status: 406, Code: "not-supported", Text: "only JSON and XML are supported"}
	}
	w.(*recorder).xml = xml
	_, err = p.one("_pretty")
	return err
}

func isXML(kind string) bool {
	return kind == "application/fhir+xml" || kind == "application/xml" || kind == "text/xml"
}

// wantsXML works out the format of the answer: what _format says, or else what Accept prefers, or else
// that of the question. ok is false if the caller wants neither JSON nor XML.
func wantsXML(format string, r *http.Request) (xml, ok bool) {
	if format != "" {
		format = strings.ReplaceAll(format, " ", "+") // a + that was not escaped
		kind, _, _ := strings.Cut(format, ";")
		if kind = strings.TrimSpace(kind); kind == "xml" || isXML(kind) {
			return true, true
		}
		return false, strings.Contains(format, "json")
	}
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	same := r.Method == "POST" && isXML(kind)
	accept := strings.Join(r.Header.Values("Accept"), ",")
	if strings.TrimSpace(accept) == "" {
		return same, true
	}
	best := 0.0
	for one := range strings.SplitSeq(accept, ",") {
		kind, options, _ := strings.Cut(one, ";")
		kind = strings.ToLower(strings.TrimSpace(kind))
		q := 1.0
		for o := range strings.SplitSeq(options, ";") {
			if v, found := strings.CutPrefix(strings.TrimSpace(o), "q="); found {
				if n, err := strconv.ParseFloat(v, 64); err == nil {
					q = n
				}
			}
		}
		any := kind == "*/*" || kind == "application/*"
		if q > best && (any || isXML(kind) || strings.Contains(kind, "json")) {
			best, ok = q, true
			xml = isXML(kind) || any && same
		}
	}
	return xml, ok
}

// one returns a parameter that can be there once, or "".
func (p params) one(name string) (string, error) {
	p.used[name] = true
	v := p.values[name]
	if len(v) > 1 {
		return "", bad("the parameter " + name + " is there more than once")
	}
	if len(v) == 0 {
		return "", nil
	}
	if strings.IndexByte(v[0], 0) >= 0 || len(v[0]) > 4000 {
		return "", bad("the parameter " + name + " is not valid")
	}
	return v[0], nil
}

// all reads several parameters, in order.
func (p params) all(into map[string]*string) error {
	for name, to := range into {
		v, err := p.one(name)
		if err != nil {
			return err
		}
		*to = v
	}
	return nil
}

func (p params) boolean(name string) (value, there bool, err error) {
	v, err := p.one(name)
	if err != nil || v == "" {
		return false, false, err
	}
	if v != "true" && v != "false" {
		return false, false, bad("the parameter " + name + " must be true or false")
	}
	return v == "true", true, nil
}

func (p params) number(name string, otherwise int) (int, error) {
	v, err := p.one(name)
	if err != nil || v == "" {
		return otherwise, err
	}
	n, err := strconv.ParseUint(v, 10, 31)
	if err != nil {
		return 0, bad("the parameter " + name + " must be a number")
	}
	return int(n), nil
}

// choice reads which versions of code systems to use, each as its address, | and the version.
func (p params) choice() (answer.Choice, error) {
	var c answer.Choice
	for name, to := range map[string]*map[string]string{"system-version": &c.Default, "force-system-version": &c.Force, "check-system-version": &c.Check} {
		if len(p.values[name]) > 100 {
			return c, bad("the parameter " + name + " is there too often")
		}
		for _, v := range p.values[name] {
			url, version, ok := strings.Cut(v, "|")
			if !ok || url == "" || version == "" || strings.Contains(version, "|") {
				return c, bad("the parameter " + name + " must be an address, | and a version")
			}
			if *to == nil {
				*to = map[string]string{}
			}
			if have := (*to)[url]; have != "" && have != version {
				return c, bad("the parameter " + name + " names two versions of one code system")
			}
			(*to)[url] = version
		}
		p.used[name] = true
	}
	return c, nil
}

func (p params) unused() error {
	if p.set != "" && !p.used["valueSet"] {
		return &answer.Problem{Status: 422, Code: "not-supported", Text: "a parameter is not supported; /fhir/metadata has a link to the list"}
	}
	for name := range p.values {
		if !p.used[name] {
			return &answer.Problem{Status: 422, Code: "not-supported", Text: "a parameter is not supported; /fhir/metadata has a link to the list"}
		}
	}
	for name := range p.codings {
		if !p.used[name] {
			return &answer.Problem{Status: 422, Code: "not-supported", Text: "a parameter is not supported; /fhir/metadata has a link to the list"}
		}
	}
	return nil
}

// theCodes returns the code that a request asks about. Only a CodeableConcept has several.
func (p params) theCodes(system, version string) ([]coding, error) {
	var c coding
	if err := p.all(map[string]*string{"code": &c.Code, "display": &c.Display}); err != nil {
		return nil, err
	}
	p.used["coding"], p.used["codeableConcept"] = true, true
	one, many := p.codings["coding"], p.codings["codeableConcept"]
	ways := len(one)
	if c.Code != "" {
		ways++
	}
	if len(many) > 0 {
		ways++
	}
	if ways != 1 {
		return nil, bad("give exactly one of code, coding and codeableConcept")
	}
	if c.Code != "" {
		c.System, c.Version = system, version
		return []coding{c}, nil
	}
	for i := range one {
		one[i].place = "Coding."
	}
	for i := range many {
		many[i].place = fmt.Sprintf("CodeableConcept.coding[%d].", i)
	}
	list := append(one, many...)
	if len(list) > 50 {
		return nil, bad("the CodeableConcept has too many codes")
	}
	for i := range list {
		if list[i].Version == "" {
			list[i].Version = version
		}
	}
	return list, nil
}
