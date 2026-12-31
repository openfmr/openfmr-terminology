package source

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/openfmr/openfmr-terminology/internal/archive"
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
	CaseSensitive                                                             *bool
	Property                                                                  []struct{ Code, URI, Type string }
	Concept                                                                   []fhirConcept
}

// FHIR reads the code systems, value sets and maps of a FHIR package, or of single JSON files.
func FHIR(s *archive.Set, o Options, out Out) error {
	size := sizes(s.Files)
	if err := out.Stage("reading the resources", size); err != nil {
		return err
	}
	seen, found := map[string]bool{}, 0
	err := s.Each(func(name string, size int64, r io.Reader) error {
		base := path.Base(name)
		folder := path.Dir(name)
		if !strings.HasSuffix(base, ".json") || base == "package.json" || strings.HasPrefix(base, ".") ||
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
		var head struct{ ResourceType, URL, Version string }
		if err := json.Unmarshal(b, &head); err != nil {
			return wrap(errors.New("it is not valid JSON"))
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
		key := head.ResourceType + " " + head.URL + "|" + head.Version
		if seen[key] {
			return wrap(errors.New("the same version is in the package twice"))
		}
		seen[key] = true
		if head.ResourceType != "CodeSystem" {
			if head.ResourceType == "ConceptMap" {
				var c conceptMap
				if err := json.Unmarshal(b, &c); err != nil {
					return wrap(errors.New("it is not a valid ConceptMap"))
				}
				if err := c.write(out); err != nil {
					return wrap(err)
				}
			}
			return out.Resource(Resource{head.ResourceType, head.URL, head.Version, b})
		}
		var c codeSystem
		if err := json.Unmarshal(b, &c); err != nil {
			return wrap(errors.New("it is not a valid CodeSystem"))
		}
		if err := c.write(out); err != nil {
			return wrap(err)
		}
		return nil
	})
	if err == nil && found == 0 {
		err = errors.New("it has no CodeSystem, ValueSet or ConceptMap")
	}
	return err
}

func (c *codeSystem) write(out Out) error {
	switch c.Content {
	case "complete", "fragment", "example", "not-present":
	case "supplement":
		out.Note("%s only adds to another code system, which is not supported yet, and was left out", c.URL)
		return nil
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
	for _, p := range c.Property {
		defined = append(defined, p.Code)
	}
	use, err := out.System(System{URL: c.URL, Version: c.Version, Title: title, Language: c.Language, Content: c.Content, Hierarchy: hierarchy, Properties: defined, Notice: c.Copyright, CaseSensitive: c.CaseSensitive})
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
