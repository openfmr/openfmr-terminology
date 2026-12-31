package server

import (
	"errors"
	"slices"
	"strings"

	"github.com/openfmr/openfmr-terminology/internal/answer"
)

func translate(t *answer.Tx, p params) (any, error) {
	var a answer.Translate
	var system, version string
	if err := p.all(map[string]*string{"url": &a.URL, "conceptMapVersion": &a.MapVersion, "system": &system, "version": &version,
		"source": &a.SourceSet, "target": &a.TargetSet, "targetsystem": &a.TargetSystem}); err != nil {
		return nil, err
	}
	var err error
	if a.Reverse, _, err = p.boolean("reverse"); err != nil {
		return nil, err
	}
	codes, err := p.theCodes(system, version)
	if err != nil {
		return nil, err
	}
	var r answer.Translation
	var doubt error
	for _, c := range codes {
		a.System, a.Version, a.Code = c.System, c.Version, c.Code
		one, err := t.Translate(a)
		var problem *answer.Problem
		if errors.As(err, &problem) {
			doubt = err
			continue
		}
		if err != nil {
			return nil, err
		}
		r.Yes = r.Yes || one.Yes
		r.Matches = append(r.Matches, one.Matches...)
		if one.Why != "" {
			r.Why = one.Why
		}
	}
	if doubt != nil {
		if !r.Yes {
			return nil, doubt
		}
		r.Why = "there can be more matches, because not all codes could be translated"
	} else if r.Yes && len(codes) > 1 {
		r.Why = ""
	}

	list := []object{{"name": "result", "valueBoolean": r.Yes}}
	var said []string
	if r.Why != "" {
		said = append(said, r.Why)
	}
	for _, m := range r.Matches {
		if m.Comment != "" && !slices.Contains(said, m.Comment) && len(said) < 10 {
			said = append(said, m.Comment)
		}
	}
	if len(said) > 0 {
		list = append(list, object{"name": "message", "valueString": strings.Join(said, "; ")})
	}
	for _, m := range r.Matches {
		parts := []object{}
		if m.Equivalence != "" {
			parts = append(parts, object{"name": "equivalence", "valueCode": m.Equivalence})
		}
		if m.Code != "" {
			parts = append(parts, object{"name": "concept", "valueCoding": aCoding(m.System, m.Version, m.Code, m.Display)})
		}
		for _, x := range m.Products {
			parts = append(parts, object{"name": "product", "part": []object{{"name": "element", "valueUri": x.Property}, {"name": "concept", "valueCoding": aCoding(x.System, "", x.Value, x.Display)}}})
		}
		list = append(list, object{"name": "match", "part": append(parts, object{"name": "source", "valueUri": m.Map})})
	}
	return parameters(list...), nil
}

func aCoding(system, version, code, display string) object {
	o := object{"code": code}
	for name, v := range map[string]string{"system": system, "version": version, "display": display} {
		if v != "" {
			o[name] = v
		}
	}
	return o
}
