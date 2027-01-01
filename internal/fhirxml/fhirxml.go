// Package fhirxml turns resources of FHIR R4 from XML into JSON and back. What the definitions of FHIR
// don't have is refused, because leaving it out could change what a resource says.
package fhirxml

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	space    = "http://hl7.org/fhir"
	xhtml    = "http://www.w3.org/1999/xhtml"
	maxDepth = 1000
)

//go:embed definitions.txt
var text string

type field struct {
	name, kind string
	list, attr bool
	choice     bool // name has the type at its end, such as valueCode
}

type definition struct {
	base   string
	fields []field
	byName map[string]int
}

var types = parse()

func parse() map[string]*definition {
	all := map[string]*definition{}
	var open string
	var order []*definition
	var now *definition
	for line := range strings.Lines(text) {
		part := strings.Fields(line)
		switch {
		case part[0] == "#":
		case part[0] == "*":
			open = part[1]
		case part[0][0] == '@':
			now = &definition{byName: map[string]int{}}
			if len(part) > 1 && part[1] != "." {
				now.base = part[1]
			}
			all[part[0][1:]] = now
			order = append(order, now)
		default:
			f := field{name: part[0], kind: part[1], list: len(part) > 2}
			if f.kind == "String" { // only ids of elements and the address of an extension are like this
				f.kind, f.attr = "string", true
			}
			if f.kind == "*" {
				f.kind = open
			}
			if name, ok := strings.CutSuffix(f.name, "[x]"); ok {
				for kind := range strings.SplitSeq(f.kind, "|") {
					now.fields = append(now.fields, field{name: name + strings.ToUpper(kind[:1]) + kind[1:], kind: kind, choice: true})
				}
				continue
			}
			if i := strings.IndexByte(f.kind, '|'); i >= 0 {
				f.kind = f.kind[:i] // the same kind, such as references to different things
			}
			now.fields = append(now.fields, f)
		}
	}
	// The id of a resource is an element, although its definition says the same as for the others.
	for i, f := range all["Resource"].fields {
		if f.name == "id" {
			all["Resource"].fields[i].attr = false
		}
	}
	done := map[*definition]bool{}
	var complete func(d *definition)
	complete = func(d *definition) {
		if done[d] {
			return
		}
		done[d] = true
		if b := all[d.base]; b != nil {
			complete(b)
			d.fields = append(append([]field{}, b.fields...), d.fields...)
		}
		for i, f := range d.fields {
			d.byName[f.name] = i
		}
	}
	for _, d := range order {
		complete(d)
	}
	return all
}

func simple(kind string) bool { return kind[0] >= 'a' && kind[0] <= 'z' }

func resource(name string) *definition {
	d := types[name]
	for b := d; b != nil; b = types[b.base] {
		if b == types["Resource"] {
			return d
		}
	}
	return nil
}

// FromJSON writes a resource as XML.
func FromJSON(b []byte) ([]byte, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v map[string]any
	if err := d.Decode(&v); err != nil {
		return nil, errors.New("it is not valid JSON")
	}
	w := &writer{}
	w.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	w.resource(v, ` xmlns="`+space+`"`)
	return w.Bytes(), w.err
}

type writer struct {
	bytes.Buffer
	err error
}

func (w *writer) fail(format string, args ...any) {
	if w.err == nil {
		w.err = fmt.Errorf(format, args...)
	}
}

func (w *writer) resource(v map[string]any, attr string) {
	name, _ := v["resourceType"].(string)
	d := resource(name)
	if d == nil {
		w.fail("it has a resource that FHIR R4 does not have")
		return
	}
	w.WriteString("<" + name + attr + ">")
	w.fields(name, d, v, true)
	w.WriteString("</" + name + ">")
}

func (w *writer) attribute(name string, v any) {
	var s string
	switch v := v.(type) {
	case string:
		s = v
	case json.Number:
		s = v.String()
	case bool:
		s = fmt.Sprint(v)
	default:
		w.fail("the element %s has a value that is not simple", name)
		return
	}
	for _, r := range s {
		if r < ' ' && r != '\t' && r != '\n' && r != '\r' || r == 0xfffe || r == 0xffff {
			w.fail("it has a character that XML does not allow")
			return
		}
	}
	w.WriteString(" " + name + `="`)
	_ = xml.EscapeText(w, []byte(s))
	w.WriteByte('"')
}

// fields writes what is in an element.
func (w *writer) fields(name string, d *definition, v map[string]any, root bool) {
	for key := range v {
		plain := strings.TrimPrefix(key, "_")
		i, ok := d.byName[plain]
		if root && key == "resourceType" {
			continue
		}
		if !ok || plain != key && (!simple(d.fields[i].kind) || d.fields[i].attr) {
			w.fail("%s has something that FHIR R4 does not have", name)
			return
		}
	}
	for _, f := range d.fields {
		x, more := v[f.name], v["_"+f.name]
		if f.attr || x == nil && more == nil {
			continue
		}
		if !f.list {
			w.element(f, x, more)
			continue
		}
		list, ok := x.([]any)
		extra, ok2 := more.([]any)
		if !ok && x != nil || !ok2 && more != nil {
			w.fail("%s in %s must be a list", f.name, name)
			return
		}
		for i := range max(len(list), len(extra)) {
			var a, b any
			if i < len(list) {
				a = list[i]
			}
			if i < len(extra) {
				b = extra[i]
			}
			w.element(f, a, b)
		}
	}
}

func (w *writer) element(f field, v, more any) {
	if w.err != nil {
		return
	}
	switch {
	case f.kind == "xhtml":
		s, _ := v.(string)
		if more != nil || !page(s) {
			w.fail("the text of a resource is not valid XHTML")
			return
		}
		w.WriteString(strings.TrimSpace(s))
		return
	case simple(f.kind):
		w.WriteString("<" + f.name)
		extra, ok := more.(map[string]any)
		if !ok && more != nil {
			w.fail("what is added to %s is not an object", f.name)
			return
		}
		if extra["id"] != nil {
			w.attribute("id", extra["id"])
		}
		if v != nil {
			w.attribute("value", v)
		}
		w.inside(f.name, types["Element"], extra)
		return
	}
	o, ok := v.(map[string]any)
	if !ok {
		w.fail("%s is not an object", f.name)
		return
	}
	w.WriteString("<" + f.name)
	if f.kind == "Resource" {
		w.WriteByte('>')
		w.resource(o, "")
		w.WriteString("</" + f.name + ">")
		return
	}
	d := types[f.kind]
	for _, x := range d.fields {
		if x.attr && o[x.name] != nil {
			w.attribute(x.name, o[x.name])
		}
	}
	w.inside(f.name, d, o)
}

// inside writes the content of an element and its end.
func (w *writer) inside(name string, d *definition, o map[string]any) {
	w.WriteByte('>')
	start := w.Len()
	w.fields(name, d, o, false)
	if w.Len() == start {
		w.Truncate(start - 1)
		w.WriteString("/>")
		return
	}
	w.WriteString("</" + name + ">")
}

// page reports whether a text is one element div of XHTML that can be a part of a document.
func page(s string) bool {
	d := reader([]byte(s))
	depth, done := 0, false
	for {
		t, err := d.Token()
		if err == io.EOF {
			return done
		}
		if err != nil {
			return false
		}
		switch t := t.(type) {
		case xml.StartElement:
			if depth == 0 && (done || t.Name.Local != "div" || t.Name.Space != xhtml) || !strings.HasPrefix(strings.TrimSpace(s), "<div") {
				return false
			}
			if depth++; depth > maxDepth {
				return false
			}
		case xml.EndElement:
			depth--
			done = depth == 0
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(t)) > 0 {
				return false
			}
		case xml.Directive, xml.ProcInst:
			return false
		}
	}
}

// reader allows no names for characters that only HTML has, because the document would not be valid.
func reader(b []byte) *xml.Decoder { return xml.NewDecoder(bytes.NewReader(b)) }

// ToJSON reads a resource in XML and writes it as JSON.
func ToJSON(b []byte) ([]byte, error) {
	if !utf8.Valid(b) {
		return nil, errors.New("it is not UTF-8")
	}
	r := &read{d: reader(b), b: b}
	for {
		t, err := r.d.Token()
		if err != nil {
			return nil, errors.New("it is not valid XML")
		}
		switch t := t.(type) {
		case xml.StartElement:
			v, err := r.resource(t, 0)
			if err != nil {
				return nil, err
			}
			for {
				switch t, err := r.d.Token(); t := t.(type) {
				case nil:
					if err != io.EOF {
						return nil, errors.New("it is not valid XML")
					}
					return json.Marshal(v)
				case xml.Comment:
				case xml.CharData:
					if len(bytes.TrimSpace(t)) > 0 {
						return nil, errors.New("there is something after the resource")
					}
				default:
					return nil, errors.New("there is something after the resource")
				}
			}
		case xml.Directive:
			return nil, errors.New("it has a document type, which FHIR does not allow")
		case xml.CharData:
			if len(bytes.TrimSpace(bytes.TrimPrefix(t, []byte("\uFEFF")))) > 0 {
				return nil, errors.New("it is not valid XML")
			}
		}
	}
}

type read struct {
	d *xml.Decoder
	b []byte
}

func (r *read) resource(t xml.StartElement, depth int) (map[string]any, error) {
	d := resource(t.Name.Local)
	if d == nil || t.Name.Space != space {
		return nil, errors.New("it has a resource that FHIR R4 does not have")
	}
	v, err := r.fields(t, d, depth)
	if err == nil {
		v["resourceType"] = t.Name.Local
	}
	return v, err
}

// fields reads the attributes and the content of an element, up to its end.
func (r *read) fields(t xml.StartElement, d *definition, depth int) (map[string]any, error) {
	name := t.Name.Local
	if depth > maxDepth {
		return nil, errors.New("it is too deep")
	}
	v := map[string]any{}
	for _, a := range t.Attr {
		i, ok := d.byName[a.Name.Local]
		switch {
		case a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns", a.Name.Space == "http://www.w3.org/2001/XMLSchema-instance" && a.Name.Local == "schemaLocation":
		case a.Name.Space != "" || !ok || !d.fields[i].attr:
			return nil, fmt.Errorf("%s has an attribute that FHIR R4 does not have", name)
		default:
			v[a.Name.Local] = a.Value
		}
	}
	sizes := map[string]int{} // how many there are of each list
	for {
		before := r.d.InputOffset()
		t, err := r.d.Token()
		if err != nil {
			return nil, errors.New("it is not valid XML")
		}
		switch t := t.(type) {
		case xml.EndElement:
			for key, n := range sizes { // both lists of a simple element are equally long, or one is not there
				for _, k := range []string{key, "_" + key} {
					if list, ok := v[k].([]any); ok && len(list) < n {
						v[k] = append(list, make([]any, n-len(list))...)
					}
				}
			}
			return v, nil
		case xml.CharData:
			if len(bytes.TrimSpace(t)) > 0 {
				return nil, fmt.Errorf("%s has text, but FHIR has values only in attributes", name)
			}
		case xml.Directive, xml.ProcInst:
			return nil, errors.New("it has something that FHIR does not allow")
		case xml.StartElement:
			i, ok := d.byName[t.Name.Local]
			if !ok || d.fields[i].attr {
				return nil, fmt.Errorf("%s has an element that FHIR R4 does not have", name)
			}
			f := d.fields[i]
			want := space
			if f.kind == "xhtml" {
				want = xhtml
			}
			if t.Name.Space != want {
				return nil, fmt.Errorf("%s has an element in a wrong namespace", name)
			}
			value, more, err := r.element(t, f, before, depth+1)
			if err != nil {
				return nil, err
			}
			if !f.list {
				if v[f.name] != nil || v["_"+f.name] != nil {
					return nil, fmt.Errorf("%s has %s more than once", name, f.name)
				}
				if value != nil {
					v[f.name] = value
				}
				if more != nil {
					v["_"+f.name] = more
				}
				continue
			}
			n := sizes[f.name]
			sizes[f.name] = n + 1
			add := func(key string, x any) {
				if list, _ := v[key].([]any); x != nil {
					list = append(list, make([]any, n-len(list))...)
					v[key] = append(list, x)
				}
			}
			add(f.name, value)
			if more != nil {
				add("_"+f.name, more)
			}
		}
	}
}

func (r *read) element(t xml.StartElement, f field, before int64, depth int) (value any, more any, err error) {
	switch {
	case f.kind == "xhtml":
		if err := r.d.Skip(); err != nil {
			return nil, nil, errors.New("it is not valid XML")
		}
		s := string(r.b[before:r.d.InputOffset()])
		if !page(s) {
			return nil, nil, errors.New("the text of a resource is not valid XHTML")
		}
		return s, nil, nil
	case simple(f.kind):
		own := t
		own.Attr = nil
		there := false
		for _, a := range t.Attr {
			if a.Name.Space == "" && a.Name.Local == "value" && !there {
				there = true
				if value, err = plain(f, a.Value); err != nil {
					return nil, nil, err
				}
				continue
			}
			own.Attr = append(own.Attr, a)
		}
		extra, err := r.fields(own, types["Element"], depth)
		if err != nil {
			return nil, nil, err
		}
		if len(extra) > 0 {
			return value, extra, nil
		}
		if !there {
			return nil, nil, fmt.Errorf("%s has no value", f.name)
		}
		return value, nil, nil
	case f.kind == "Resource":
		if len(t.Attr) > 0 {
			return nil, nil, fmt.Errorf("%s has an attribute that FHIR R4 does not have", f.name)
		}
		var found map[string]any
		for {
			t, err := r.d.Token()
			if err != nil {
				return nil, nil, errors.New("it is not valid XML")
			}
			switch t := t.(type) {
			case xml.StartElement:
				if found != nil {
					return nil, nil, fmt.Errorf("%s has more than one resource", f.name)
				}
				if found, err = r.resource(t, depth); err != nil {
					return nil, nil, err
				}
			case xml.EndElement:
				if found == nil {
					return nil, nil, fmt.Errorf("%s is empty", f.name)
				}
				return found, nil, nil
			case xml.Comment:
			case xml.CharData:
				if len(bytes.TrimSpace(t)) > 0 {
					return nil, nil, fmt.Errorf("%s has text", f.name)
				}
			default:
				return nil, nil, errors.New("it has something that FHIR does not allow")
			}
		}
	}
	v, err := r.fields(t, types[f.kind], depth)
	return v, nil, err
}

// plain reads the value of a simple element.
func plain(f field, s string) (any, error) {
	switch f.kind {
	case "boolean":
		if s == "true" || s == "false" {
			return s == "true", nil
		}
		return nil, fmt.Errorf("%s must be true or false", f.name)
	case "integer", "positiveInt", "unsignedInt", "decimal":
		n := json.Number(s)
		if s == "" || strings.ContainsFunc(s, unicode.IsSpace) || s[0] != '-' && (s[0] < '0' || s[0] > '9') || !json.Valid([]byte(s)) {
			return nil, fmt.Errorf("%s must be a number", f.name)
		}
		return n, nil
	}
	return s, nil
}
