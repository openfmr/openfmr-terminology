package server

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/openfmr/openfmr-terminology/internal/answer"
)

func bad(text string) error { return &answer.Problem{Status: 400, Code: "invalid", Text: text} }

type coding struct{ System, Version, Code, Display string }

// params are the parameters of a request. All that a handler does not ask for are refused, because
// ignoring one could make the answer wrong.
type params struct {
	id      string
	values  map[string][]string
	codings map[string][]coding // of coding and codeableConcept
	used    map[string]bool
	address *url.URL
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
	default:
		return p, bad("send a Parameters resource as application/fhir+json")
	}
	var in struct {
		ResourceType string
		Parameter    []map[string]json.RawMessage
	}
	if json.Unmarshal(body, &in) != nil || in.ResourceType != "Parameters" {
		return p, bad("send a Parameters resource")
	}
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
	return p, nil
}

func (p params) format(r *http.Request) error {
	f, err := p.one("_format")
	if err != nil {
		return err
	}
	if f == "" {
		f = r.Header.Get("Accept")
	}
	if f != "" && !strings.Contains(f, "json") && !strings.Contains(f, "*/*") && !strings.Contains(f, "application/*") {
		return &answer.Problem{Status: 406, Code: "not-supported", Text: "only JSON is supported"}
	}
	_, err = p.one("_pretty")
	return err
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

func (p params) unused() error {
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
