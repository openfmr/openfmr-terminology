package source

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/openfmr/openfmr-terminology/internal/archive"
	"github.com/openfmr/openfmr-terminology/internal/fhirxml"
)

const (
	maxResource = 512 << 20
	conceptProp = "http://hl7.org/fhir/concept-properties#"
)

type fhirConcept struct {
	Code        string
	Display     string
	Definition  string
	Designation []struct {
		Language string
		Use      struct{ Code string }
		Value    string
	}
	Property []map[string]json.RawMessage
	Concept  []fhirConcept
}

type codeSystem struct {
	URL, Version, Name, Title, Language, Copyright, Content, HierarchyMeaning string
	Supplements                                                               string
	Extension                                                                 []struct {
		URL          string
		ValueBoolean bool
		Extension    []struct{ URL, ValueString string }
	}
	CaseSensitive *bool
	Property      []struct{ Code, URI, Type string }
	Concept       []fhirConcept
}

// FHIR reads the code systems, value sets and maps of a FHIR package, or of single files. XML is read only if there is no
// JSON, because publishers give the same resources in both.
func FHIR(s *archive.Set, o Options, out Out) error {
	size := sizes(s.Files)
	if err := out.Stage("reading the resources", size); err != nil {
		return err
	}
	seen, found := map[string]bool{}, 0
	ending, left := ".xml", 0
	for _, f := range s.Files {
		if strings.HasSuffix(f.Name, ".json") {
			ending = ".json"
		}
	}
	one := func(base string, b []byte) error {
		var head head
		if len(b) > 0 && json.Unmarshal(b, &head) != nil {
			return errors.New("a resource in it is not valid")
		}
		switch head.ResourceType {
		case "CodeSystem", "ValueSet", "ConceptMap":
		default:
			return nil
		}
		found++
		if head.URL == "" {
			out.Note("%s has no url, so nobody could ask for it, and it was left out", base)
			return nil
		}
		if err := head.read(b, seen, out); err != nil {
			return fmt.Errorf("%s: %w", base, err)
		}
		return nil
	}
	err := s.Each(func(name string, size int64, r io.Reader) error {
		base := path.Base(name)
		folder := path.Dir(name)
		if ending == ".json" && strings.HasSuffix(base, ".xml") {
			left++
		}
		if !strings.HasSuffix(base, ending) || base == "package.json" || strings.HasPrefix(base, ".") ||
			strings.HasSuffix(folder, "/example") || strings.HasSuffix(folder, "/openapi") || strings.HasSuffix(folder, "/other") {
			return nil
		}
		wrap := func(err error) error { return fmt.Errorf("%s: %w", base, err) }
		if size > maxResource {
			return wrap(archive.ErrTooLarge)
		}
		b, err := io.ReadAll(r)
		if err != nil {
			return wrap(err)
		}
		b = bytes.TrimPrefix(b, []byte("\uFEFF"))
		if ending == ".xml" {
			if b, err = fhirxml.ToJSON(b); err != nil {
				return wrap(err)
			}
		}
		var head head
		if err := json.Unmarshal(b, &head); err != nil {
			return wrap(errors.New("it is not valid JSON"))
		}
		if head.ResourceType == "Bundle" {
			var bundle struct {
				ModifierExtension []json.RawMessage
				Entry             []struct{ Resource json.RawMessage }
			}
			if json.Unmarshal(b, &bundle) != nil || len(bundle.ModifierExtension) > 0 {
				return wrap(errors.New("it is not a Bundle that can be understood"))
			}
			for _, e := range bundle.Entry {
				if err := one(base, e.Resource); err != nil {
					return err
				}
			}
			return nil
		}
		return one(base, b)
	})
	if err == nil && left > 0 {
		out.Note("%d XML files were left out, because there are JSON files too", left)
	}
	if err == nil && found == 0 {
		err = errors.New("it has no CodeSystem, ValueSet or ConceptMap")
	}
	return err
}

// Modified reports whether a resource has an extension anywhere that changes the meaning of what it is
// on. FHIR does not allow using it without understanding that extension.
func Modified(b []byte) bool {
	if !bytes.Contains(b, []byte(`"modifierExtension"`)) {
		return false
	}
	var all any
	if json.Unmarshal(b, &all) != nil {
		return true
	}
	var has func(v any) bool
	has = func(v any) bool {
		switch v := v.(type) {
		case map[string]any:
			for name, x := range v {
				if list, ok := x.([]any); name == "modifierExtension" && (!ok || len(list) > 0) || has(x) {
					return true
				}
			}
		case []any:
			return slices.ContainsFunc(v, has)
		}
		return false
	}
	return has(all)
}

type head struct{ ResourceType, URL, Version string }

// read reads one resource. seen has those that were read before.
func (h head) read(b []byte, seen map[string]bool, out Out) error {
	key := h.ResourceType + " " + h.URL + "|" + h.Version
	if seen[key] {
		return errors.New("the same version is there twice")
	}
	seen[key] = true
	switch h.ResourceType {
	case "CodeSystem":
		var c codeSystem
		if err := json.Unmarshal(b, &c); err != nil {
			return errors.New("it is not a valid CodeSystem")
		}
		if Modified(b) {
			if !out.LeavesOut() {
				return errors.New("it has an extension that changes its meaning")
			}
			out.Note("%s has an extension that changes its meaning, which this server does not know, and was left out", c.URL)
			return nil
		}
		return c.write(out)
	case "ConceptMap":
		var c conceptMap
		if err := json.Unmarshal(b, &c); err != nil {
			return errors.New("it is not a valid ConceptMap")
		}
		c.changed = Modified(b)
		if err := c.write(out); err != nil {
			return err
		}
	}
	return out.Resource(Resource{h.ResourceType, h.URL, h.Version, b})
}

// Resources reads resources that someone sent, one JSON text for each.
func Resources(list []json.RawMessage, out Out) error {
	seen := map[string]bool{}
	for _, b := range list {
		var head head
		if err := json.Unmarshal(b, &head); err != nil {
			return errors.New("it is not valid")
		}
		switch head.ResourceType {
		case "CodeSystem", "ValueSet", "ConceptMap":
		default:
			return errors.New("it is not a CodeSystem, ValueSet or ConceptMap")
		}
		if head.URL == "" {
			return errors.New("it has no url")
		}
		if err := head.read(b, seen, out); err != nil {
			return err
		}
	}
	return nil
}

// reserved returns the starts of codes that users can define themselves. They are right, although the code
// system does not list them. If the start is not clear, it is "", which is the start of every code.
func (c *codeSystem) reserved() []string {
	var starts []string
	for _, x := range c.Extension {
		if x.URL != "http://hl7.org/fhir/StructureDefinition/codesystem-reservedCodeSpace" {
			continue
		}
		start := ""
		for _, part := range x.Extension {
			if part.URL != "reservedCodeSpace" {
				continue
			}
			if pattern, err := regexp.Compile(strings.TrimPrefix(part.ValueString, "^")); err == nil {
				start, _ = pattern.LiteralPrefix()
			}
		}
		starts = append(starts, start)
	}
	return starts
}

func (c *codeSystem) write(out Out) error {
	switch c.Content {
	case "complete", "fragment", "example", "not-present":
	case "supplement":
		if c.Supplements == "" {
			if !out.LeavesOut() {
				return errors.New("it is a supplement and does not say of what")
			}
			out.Note("%s is a supplement and does not say of what, and was left out", c.URL)
			return nil
		}
	default:
		return errors.New("its content is not one that FHIR knows")
	}
	title := c.Title
	if title == "" {
		title = c.Name
	}
	hierarchy := c.HierarchyMeaning
	if hierarchy == "" {
		hierarchy = "is-a"
	}
	var defined []string
	meanings := map[string]string{}
	for _, p := range c.Property {
		defined = append(defined, p.Code)
		name, ok := strings.CutPrefix(p.URI, conceptProp)
		if !ok && p.URI == "" {
			name = p.Code
		}
		if name == "status" || name == "inactive" || name == "deprecated" {
			meanings[p.Code] = name
		}
	}
	of, ofVersion, _ := strings.Cut(c.Supplements, "|")
	global := false
	for _, x := range c.Extension {
		global = global || x.URL == "http://hl7.org/fhir/StructureDefinition/codesystem-supplement-global" && x.ValueBoolean
	}
	if c.Content != "supplement" {
		of, ofVersion, global = "", "", false
	}
	use, err := out.System(System{Unsure: c.reserved(), Supplements: of, SupplementsVersion: ofVersion, Global: global, URL: c.URL, Version: c.Version, Title: title, Language: c.Language, Content: c.Content, Hierarchy: hierarchy, Properties: defined, Meanings: meanings, Notice: c.Copyright, CaseSensitive: c.CaseSensitive})
	if err != nil || !use {
		return err
	}
	kinds, meaning := map[string]string{}, map[string]string{}
	for _, p := range c.Property {
		kinds[p.Code] = p.Type
		if name, ok := strings.CutPrefix(p.URI, conceptProp); ok {
			meaning[p.Code] = name
		}
	}
	for _, name := range []string{"parent", "child", "subsumedBy", "subsumes", "notSelectable", "inactive", "status"} {
		if _, ok := meaning[name]; !ok {
			meaning[name] = name
		}
	}
	type pair struct{ child, parent string }
	var pairs []pair
	var walk func(list []fhirConcept, up string) error
	walk = func(list []fhirConcept, up string) error {
		for i := range list {
			x := &list[i]
			if out.Has(x.Code) {
				return errors.New("a code is there twice")
			}
			one := Concept{Code: x.Code, Display: x.Display}
			var properties []Property
			for _, raw := range x.Property {
				var code string
				if json.Unmarshal(raw["code"], &code) != nil || code == "" {
					return errors.New("a property has no code")
				}
				kind, value, err := propertyValue(raw)
				if err != nil {
					return err
				}
				properties = append(properties, Property{code, kind, value})
				switch m := meaning[code]; {
				case (m == "parent" || m == "subsumedBy") && kind == "code":
					pairs = append(pairs, pair{x.Code, value})
				case (m == "child" || m == "subsumes") && kind == "code":
					pairs = append(pairs, pair{value, x.Code})
				case m == "notSelectable" && value == "true":
					one.Abstract = true
				case m == "inactive" && value == "true", m == "status" && (value == "retired" || value == "inactive"):
					one.Inactive = true
				}
			}
			if err := out.Concept(one); err != nil {
				return err
			}
			if up != "" {
				pairs = append(pairs, pair{x.Code, up})
			}
			for _, p := range properties {
				if err := out.Property(x.Code, p); err != nil {
					return err
				}
			}
			if x.Definition != "" {
				if err := out.Name(x.Code, Name{Language: c.Language, Kind: "definition", Text: x.Definition}); err != nil {
					return err
				}
			}
			for _, d := range x.Designation {
				if d.Value == "" {
					continue
				}
				if err := out.Name(x.Code, Name{Language: d.Language, Kind: d.Use.Code, Text: d.Value}); err != nil {
					return err
				}
			}
			if err := walk(x.Concept, x.Code); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(c.Concept, ""); err != nil {
		return err
	}
	if c.Content == "supplement" {
		return nil // only the code system itself says what is under what
	}
	if hierarchy != "is-a" && len(pairs) > 0 {
		out.Note("%s: its hierarchy means %.20q, not is-a, so whether a code is under another is answered with \"not known\"", c.URL, hierarchy)
	}
	for _, p := range pairs {
		if !out.Has(p.child) || !out.Has(p.parent) {
			if c.Content == "complete" {
				return errors.New("a code is under one that is not there")
			}
			continue
		}
		if err := out.Parent(p.child, p.parent); err != nil {
			return err
		}
	}
	return nil
}

func propertyValue(raw map[string]json.RawMessage) (kind, value string, err error) {
	for key, v := range raw {
		name, ok := strings.CutPrefix(key, "value")
		if !ok {
			continue
		}
		var s string
		if json.Unmarshal(v, &s) != nil {
			s = string(v) // numbers, booleans and Coding, as written
		}
		return strings.ToLower(name[:min(1, len(name))]) + name[min(1, len(name)):], s, nil
	}
	return "", "", errors.New("a property has no value")
}
