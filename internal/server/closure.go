package server

import (
	"strconv"
	"time"

	"github.com/openfmr/openfmr-terminology/internal/answer"
)

// closure keeps a table for another program, see [answer.Closure].
func closure(t *answer.Tx, p params) (any, error) {
	var name, version string
	if err := p.all(map[string]*string{"name": &name, "version": &version}); err != nil {
		return nil, err
	}
	reset, _, err := p.boolean("reset")
	if err != nil {
		return nil, err
	}
	dispose, _, err := p.boolean("dispose")
	if err != nil {
		return nil, err
	}
	p.used["concept"] = true
	if len(p.values["concept"]) > 0 {
		return nil, bad("concept must be a Coding")
	}
	if len(p.sent) > 0 {
		return nil, &answer.Problem{Status: 422, Code: "not-supported", Text: "a closure table can't use definitions that come with the question, because they are not kept; load them"}
	}
	if t.Choice.Default != nil || t.Choice.Force != nil || t.Choice.Check != nil {
		return nil, &answer.Problem{Status: 422, Code: "not-supported", Text: "for a closure table, name the version in each Coding"}
	}
	var codes []answer.Coding
	for _, c := range p.codings["concept"] {
		codes = append(codes, answer.Coding{System: c.System, Version: c.Version, Code: c.Code})
	}
	// Before anything changes: what is not understood could have changed the meaning.
	if err := p.unused(); err != nil {
		return nil, err
	}
	var x answer.Closure
	switch {
	case name == "":
		return nil, bad("name the closure table with name")
	case dispose && (reset || version != "" || codes != nil), version != "" && (reset || codes != nil):
		return nil, bad("these parameters can't be together")
	case dispose:
		err = t.EndClosure(name)
	case version != "":
		x, err = t.ReplayClosure(name, version)
	default:
		if reset || codes == nil {
			if err := t.StartClosure(name); err != nil {
				return nil, err
			}
		}
		if codes != nil {
			x, err = t.AddToClosure(name, codes)
		}
	}
	if err != nil {
		return nil, err
	}
	o := object{"resourceType": "ConceptMap", "version": strconv.Itoa(x.Version), "name": "ClosureTableUpdate", "status": "active", "experimental": true,
		"date": time.Now().UTC().Format(time.RFC3339)}
	var groups []object
	for _, g := range x.Groups {
		var elements []object
		var targets []object
		for i, l := range g.Lines {
			targets = append(targets, object{"code": l.High, "equivalence": "subsumes"})
			if i+1 == len(g.Lines) || g.Lines[i+1].Low != l.Low {
				elements = append(elements, object{"code": l.Low, "target": targets})
				targets = nil
			}
		}
		one := object{"source": g.System, "target": g.System, "element": elements}
		if g.Version != "" {
			one["sourceVersion"], one["targetVersion"] = g.Version, g.Version
		}
		groups = append(groups, one)
	}
	if groups != nil {
		o["group"] = groups
	}
	return o, nil
}
