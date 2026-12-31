package source

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// Map says which codes of one code system match which of another.
type Map struct {
	URL, Version string
	// SourceSet and TargetSet are the value sets that it is for, if it says so.
	SourceSet, TargetSet string
	// Refused says why the map can't be used. It is saved without its codes, so that nobody takes a
	// missing match for "no match".
	Refused string
	Groups  []MapGroup
}

// MapGroup has the matches between two code systems. The names are empty if the files don't say them.
type MapGroup struct {
	Source        string `json:"source"`
	SourceVersion string `json:"sourceVersion,omitempty"`
	Target        string `json:"target"`
	TargetVersion string `json:"targetVersion,omitempty"`
	// Unmapped is what to do with codes that the group does not have: "", provided, fixed or other-map.
	// Code and Display are for fixed.
	Unmapped string `json:"unmapped,omitempty"`
	Code     string `json:"code,omitempty"`
	Display  string `json:"display,omitempty"`
}

// Mapping is one match. Target is empty if the map says that there is none, or does not say.
type Mapping struct {
	Map, Group                                  int
	Code, Target, Display, Equivalence, Comment string
	Depends                                     bool // only right together with other facts
	Products                                    []Product
}

// Product is something else that a match brings.
type Product struct {
	Property string `json:"property"`
	System   string `json:"system,omitempty"`
	Value    string `json:"value"`
	Display  string `json:"display,omitempty"`
}

var equivalences = []string{"relatedto", "equivalent", "equal", "wider", "subsumes", "narrower", "specializes", "inexact", "unmatched", "disjoint"}

type modifiers struct{ ModifierExtension []json.RawMessage }

type conceptMap struct {
	modifiers
	URL, Version                                           string
	SourceURI, SourceCanonical, TargetURI, TargetCanonical string
	Group                                                  []struct {
		modifiers
		Source, SourceVersion, Target, TargetVersion string
		Element                                      []struct {
			modifiers
			Code   string
			Target []struct {
				modifiers
				Code, Display, Equivalence, Comment string
				DependsOn                           []json.RawMessage
				Product                             []Product
			}
		}
		Unmapped *struct {
			modifiers
			Mode, Code, Display string
		}
	}
}

func (c *conceptMap) write(out Out) error {
	m := Map{URL: c.URL, Version: c.Version, SourceSet: c.SourceURI + c.SourceCanonical, TargetSet: c.TargetURI + c.TargetCanonical}
	changed := len(c.ModifierExtension) > 0
	for _, g := range c.Group {
		one := MapGroup{Source: g.Source, SourceVersion: g.SourceVersion, Target: g.Target, TargetVersion: g.TargetVersion}
		changed = changed || len(g.ModifierExtension) > 0
		if u := g.Unmapped; u != nil {
			one.Unmapped, one.Code, one.Display = u.Mode, u.Code, u.Display
			changed = changed || len(u.ModifierExtension) > 0
			if !slices.Contains([]string{"provided", "fixed", "other-map"}, u.Mode) || u.Mode == "fixed" && u.Code == "" {
				m.Refused = "the map does not say clearly what to do with codes that it does not have"
			}
		}
		m.Groups = append(m.Groups, one)
		for _, e := range g.Element {
			changed = changed || len(e.ModifierExtension) > 0
			if e.Code == "" {
				m.Refused = "the map has a part without a code"
			}
			for _, t := range e.Target {
				changed = changed || len(t.ModifierExtension) > 0
				if !slices.Contains(equivalences, t.Equivalence) {
					m.Refused = "the map does not say how close its matches are in the way of FHIR R4"
				}
			}
		}
	}
	if changed {
		m.Refused = "the map has an extension that changes its meaning"
	}
	if m.Refused != "" {
		out.Note("%s can't be used: %s", c.URL, m.Refused)
	}
	id, err := out.Map(m)
	if err != nil || m.Refused != "" {
		return err
	}
	for i, g := range c.Group {
		for _, e := range g.Element {
			if len(e.Target) == 0 {
				if err := out.Mapping(Mapping{Map: id, Group: i, Code: e.Code}); err != nil {
					return err
				}
			}
			for _, t := range e.Target {
				if err := out.Mapping(Mapping{Map: id, Group: i, Code: e.Code, Target: t.Code, Display: t.Display, Equivalence: t.Equivalence,
					Comment: t.Comment, Depends: len(t.DependsOn) > 0, Products: t.Product}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// SNOMEDMap starts the addresses of the maps that SNOMED CT brings itself.
const SNOMEDMap = snomedURL + "?fhir_cm="

// associations are the reference sets that FHIR R4 defines as maps, with how close their matches are.
var associations = map[string]string{
	"900000000000523009": "inexact",
	"900000000000526001": "equivalent",
	"900000000000527005": "equal",
	"900000000000530003": "inexact",
}

// refsetMaps reads the maps among the reference sets of SNOMED CT.
type refsetMaps struct {
	out     Out
	version string
	systems map[string]string // which code system a simple map leads to, or comes from
	ids     map[string]int    // by reference set, -1 for one that can't be used
}

func (m *refsetMaps) row(r row) error {
	refset := strings.Clone(r.get("refsetId"))
	column := ""
	for _, name := range []string{"mapTarget", "mapSource", "targetComponentId"} {
		if r.has(name) {
			column = name
		}
	}
	if column == "" {
		return nil
	}
	id, known := m.ids[refset]
	equivalence := "relatedto" // the files don't say how close
	if column == "targetComponentId" {
		equivalence = associations[refset]
	}
	if !known {
		one := Map{URL: SNOMEDMap + refset, Version: m.version, SourceSet: snomedURL + "?fhir_vs"}
		g := MapGroup{Source: snomedURL, SourceVersion: m.version, Target: m.systems[refset]}
		switch column {
		case "mapSource":
			g = MapGroup{Source: m.systems[refset], Target: snomedURL, TargetVersion: m.version}
			one.SourceSet, one.TargetSet = "", one.SourceSet
		case "targetComponentId":
			g.Target, g.TargetVersion, one.TargetSet = snomedURL, m.version, one.SourceSet
		}
		one.Groups = []MapGroup{g}
		switch simple := r.width() == 7; { // id, effectiveTime, active, moduleId, refsetId, referencedComponentId and column
		case r.has("mapRule"):
			one.Refused = "this map has rules, such as the age of the patient, which this server does not support"
		case !simple:
			one.Refused = "this kind of SNOMED CT map is not supported"
		case equivalence == "":
			one.Refused = "FHIR does not say what this association of SNOMED CT means as a map"
		}
		var err error
		if id, err = m.out.Map(one); err != nil {
			return err
		}
		if one.Refused != "" {
			id = -1
		} else if g.Source == "" || g.Target == "" {
			m.out.Note("the files don't say which code system the map %s is for; you can name it with -map-system %s=ADDRESS when you load", refset, refset)
		}
		m.ids[refset] = id
	}
	if id < 0 {
		return nil
	}
	code, target := strings.Clone(r.get("referencedComponentId")), strings.Clone(r.get(column))
	if column == "mapSource" {
		code, target = target, code
	}
	if code == "" {
		return errors.New("a map has a line without a code")
	}
	return m.out.Mapping(Mapping{Map: id, Code: code, Target: target, Equivalence: equivalence})
}

// unknown returns a reference set that was named with a code system, but is no simple map in the files.
func (m *refsetMaps) unknown() string {
	for refset := range m.systems {
		if _, ok := m.ids[refset]; !ok || associations[refset] != "" {
			return refset
		}
	}
	return ""
}
