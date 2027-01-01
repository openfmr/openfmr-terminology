package answer

import (
	"errors"
	"fmt"
	"slices"

	"github.com/openfmr/openfmr-terminology/internal/ecl"
	"github.com/openfmr/openfmr-terminology/internal/expression"
)

// Value sets are conditions in SQL on loaded codes. For a code that is made of several codes, this file
// works out the same conditions here. Each part is yes, no or open.

func not(t truth) truth { return yes - t }

// in answers whether the code is in a value set.
func (m *made) in(b *builder, s *set, path []*set) (truth, error) {
	if err := b.check(s, path); err != nil {
		return maybe, err
	}
	path = append(path[:len(path):len(path)], s)
	in := no
	for _, i := range s.Compose.Include {
		one, err := m.include(b, i, path)
		if err != nil {
			return maybe, err
		}
		in = max(in, one)
	}
	for _, i := range s.Compose.Exclude {
		one, err := m.include(b, i, path)
		if err != nil {
			return maybe, err
		}
		if i.System == m.v.URL && one != yes { // it may be about another version, see exclude
			if v, err := b.t.resolve(i.System, i.Version); err != nil || v.ID != m.v.ID {
				one = maybe
			}
		}
		in = min(in, not(one))
	}
	return in, nil
}

func (m *made) include(b *builder, i include, path []*set) (truth, error) {
	all := yes
	if i.System != "" {
		if i.System != m.v.URL {
			return no, nil
		}
		v, err := b.t.resolve(i.System, i.Version)
		if err != nil {
			return maybe, needs(err)
		}
		if v.ID != m.v.ID {
			return no, nil
		}
		if len(i.Concept) > 0 {
			all = no
			for _, c := range i.Concept {
				if all, err = m.same(c.Code); err != nil || all != no {
					break
				}
			}
			if err != nil {
				return maybe, err
			}
		}
		for _, f := range i.Filter {
			one, err := m.filter(b, f)
			if err != nil {
				return maybe, err
			}
			all = min(all, one)
		}
	}
	for _, url := range i.ValueSet {
		inner, err := b.inner(url)
		if err != nil {
			return maybe, err
		}
		one, err := m.in(b, inner, path)
		if err != nil {
			return maybe, err
		}
		all = min(all, one)
	}
	return all, nil
}

// same answers whether a code in a list is this one. Spaces, names and the order don't matter. One that
// says the same in another way is open.
func (m *made) same(code string) (truth, error) {
	e, err := expression.Parse(code)
	if err != nil {
		return no, nil
	}
	if e.String() == m.String() {
		return yes, nil
	}
	for _, c := range e.Codes() {
		if m.parts[c] == nil {
			found, err := m.t.find(m.v, "code = $3", c)
			if err != nil {
				return maybe, err
			}
			if found == nil {
				return no, nil
			}
			m.parts[c] = found
		}
	}
	down, err := m.covers(e, m.Expression)
	if err != nil || !down {
		return no, err
	}
	up, err := m.covers(m.Expression, e)
	if err != nil || !up {
		return no, err
	}
	return maybe, nil
}

func (m *made) filter(b *builder, f filter) (truth, error) {
	// This also finds out whether the filter can be understood at all.
	if _, err := b.filter(f, m.v); err != nil {
		return maybe, err
	}
	var e ecl.Expr
	concept := f.Property == "concept" || f.Property == "code"
	code := ecl.Concept{ID: f.Value}
	switch {
	case f.Property == "constraint":
		var err error
		if e, err = parseECL(f.Value); err != nil {
			return maybe, err
		}
	case f.Property == "expressions":
		return sure(f.Value == "true"), nil
	case concept && f.Op == "is-a", concept && f.Op == "is-not-a":
		e = ecl.Walk{Op: "<<", Of: code}
	case concept && f.Op == "descendent-of", f.Property == "ancestor" && f.Op == "=":
		e = ecl.Walk{Op: "<", Of: code}
	case concept && f.Op == "in":
		e = ecl.Members{Of: code}
	default:
		return maybe, nil
	}
	x, err := b.eclBuilder(e, m.v)
	if err != nil {
		return maybe, err
	}
	is, err := (&inECL{m, x}).in(e, m.Expression)
	if f.Op == "is-not-a" {
		is = not(is)
	}
	return is, err
}

// inECL works out ECL for an expression.
type inECL struct {
	*made
	x *eclBuilder
}

// concept answers for a code that is in the files, in the usual way.
func (q *inECL) concept(e ecl.Expr, id int32) (truth, error) {
	x := q.x.apart()
	condition, err := x.in(e, fmt.Sprintf("%d::int", id))
	if err != nil {
		return maybe, err
	}
	rows, err := q.ask("SELECT "+condition, x.b.args...)
	if err != nil {
		return maybe, err
	}
	defer rows.Close()
	var in bool
	if rows.Next() {
		err = rows.Scan(&in)
	}
	return sure(in), errors.Join(err, rows.Err())
}

func (q *inECL) in(e ecl.Expr, low *expression.Expression) (truth, error) {
	if code := low.Plain(); code != "" {
		id, err := q.know(code)
		if err != nil {
			return maybe, err
		}
		return q.concept(e, id)
	}
	switch e := e.(type) {
	case ecl.Any:
		return yes, nil
	case ecl.Members:
		return no, nil // they only have codes that are in the files
	case ecl.Walk:
		return q.walk(e, low)
	case ecl.Compound:
		answer, err := q.in(e.Parts[0], low)
		for _, p := range e.Parts[1:] {
			if err != nil {
				break
			}
			var one truth
			one, err = q.in(p, low)
			switch e.Op {
			case "AND":
				answer = min(answer, one)
			case "OR":
				answer = max(answer, one)
			case "MINUS":
				answer = min(answer, not(one))
			}
		}
		return answer, err
	case ecl.Refined:
		of, err := q.in(e.Of, low)
		if err != nil || of == no {
			return of, err
		}
		groups, err := q.all(low)
		if err != nil {
			return maybe, err
		}
		by, err := q.has(e.By, groups)
		return min(of, by), err
	}
	return maybe, nil
}

// walk can say yes, but never no: something can be under another although what is loaded does not show it.
func (q *inECL) walk(w ecl.Walk, low *expression.Expression) (truth, error) {
	if w.Op != "<" && w.Op != "<<" {
		return maybe, nil
	}
	for _, f := range low.Focus {
		id, err := q.know(f)
		if err != nil {
			return maybe, err
		}
		// Under what the concept itself is under, it is certainly also not the same.
		if is, err := q.concept(w, id); err != nil || is == yes {
			return is, err
		}
	}
	if c, ok := w.Of.(ecl.Concept); ok && w.Op == "<<" {
		is, err := q.covers(&expression.Expression{Focus: []string{c.ID}}, low)
		if err != nil || is {
			return sure(is), err
		}
	}
	return maybe, nil
}

// has answers whether the groups of an expression have what r asks for.
func (q *inECL) has(r ecl.Refinement, groups [][]fact) (truth, error) {
	switch r := r.(type) {
	case ecl.Several:
		answer := no
		if r.Op == "AND" {
			answer = yes
		}
		for _, p := range r.Parts {
			one, err := q.has(p, groups)
			if err != nil {
				return maybe, err
			}
			if r.Op == "AND" {
				answer = min(answer, one)
			} else {
				answer = max(answer, one)
			}
		}
		return answer, nil
	case ecl.Group:
		for _, g := range groups {
			one, err := q.has(r.Of, [][]fact{g})
			if err != nil || one == yes {
				return one, err
			}
		}
	case ecl.Count:
		if r.Min == 0 && r.Max < 0 {
			return yes, nil
		}
		if r.Min == 1 && r.Max < 0 {
			return q.has(r.Of, groups)
		}
	case ecl.Attribute:
		for _, f := range slices.Concat(groups...) {
			if f.value == nil {
				continue
			}
			name, err := q.concept(r.Name, f.name)
			if err != nil {
				return maybe, err
			}
			if name == no {
				continue
			}
			value, err := q.in(r.Value, f.value)
			if err != nil {
				return maybe, err
			}
			if r.Not {
				value = not(value)
			}
			if value == yes {
				return yes, nil
			}
		}
	}
	return maybe, nil // there can always be more than what was found
}
