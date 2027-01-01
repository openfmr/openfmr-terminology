package answer

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr-terminology/internal/ecl"
)

const refsets = "900000000000455006" // everything under it is a reference set

// eclMark is in the address of the value sets that SNOMED CT defines by an expression.
const eclMark = "fhir_vs=ecl/"

func parseECL(text string) (ecl.Expr, error) {
	e, err := ecl.Parse(text)
	var problem *ecl.Error
	if errors.As(err, &problem) && problem.Unsupported {
		return nil, unsupported(problem.Text)
	}
	if err != nil {
		return nil, invalid(err.Error())
	}
	return e, nil
}

// eclBuilder turns an expression into a condition in SQL. It is one condition for all codes, as for
// other value sets, and PostgreSQL finds the fast way for one code or for many.
type eclBuilder struct {
	b    *builder
	v    Version
	ids  map[string]int32
	last int // number of the last alias
}

func (b *builder) ecl(text string, v Version) (string, error) {
	e, err := parseECL(text)
	if err != nil {
		var p *Problem
		if errors.As(err, &p) { // the question is valid, but not the value set
			err = &Problem{422, p.Code, p.Text, "vs-invalid"}
		}
		return "", err
	}
	if v.URL != snomed || v.Hierarchy != "is-a" {
		return "", unsupported("ECL is only for SNOMED CT")
	}
	x := &eclBuilder{b: b, v: v, ids: map[string]int32{}}
	codes := map[string]bool{}
	collect(e, codes)
	var list []string
	for c := range codes {
		list = append(list, c)
	}
	rows, err := b.t.query(fmt.Sprintf("SELECT code, id FROM concept_l%d WHERE load_id = $1 AND version_id = $2 AND code = ANY($3)", v.LoadID), v.LoadID, v.ID, list)
	if err != nil {
		return "", err
	}
	var code string
	var id int32
	if _, err := pgx.ForEachRow(rows, []any{&code, &id}, func() error { x.ids[code] = id; return nil }); err != nil {
		return "", err
	}
	if len(x.ids) < len(codes) {
		return "", notKnown("the ECL expression has a concept that is not in the loaded version of SNOMED CT")
	}
	return x.in(e, "c.id")
}

// collect finds all concepts that an expression names.
func collect(e any, codes map[string]bool) {
	switch e := e.(type) {
	case ecl.Concept:
		codes[e.ID] = true
	case ecl.Walk:
		collect(e.Of, codes)
	case ecl.Members:
		collect(e.Of, codes)
	case ecl.Compound:
		for _, p := range e.Parts {
			collect(p, codes)
		}
	case ecl.Refined:
		collect(e.Of, codes)
		collect(e.By, codes)
	case ecl.Attribute:
		collect(e.Name, codes)
		collect(e.Value, codes)
	case ecl.Group:
		collect(e.Of, codes)
	case ecl.Several:
		for _, p := range e.Parts {
			collect(p, codes)
		}
	}
}

func (x *eclBuilder) alias() string {
	x.last++
	return fmt.Sprintf("e%d", x.last)
}

// in returns the condition that the concept whose number is in id belongs to e.
func (x *eclBuilder) in(e ecl.Expr, id string) (string, error) {
	if x.b.parts++; x.b.parts > maxParts {
		return "", unsupported("the ECL expression is too large or nested too deeply")
	}
	switch e := e.(type) {
	case ecl.Any:
		return "true", nil
	case ecl.Concept:
		return fmt.Sprintf("%s = %d", id, x.ids[e.ID]), nil
	case ecl.Walk:
		return x.walk(e, id)
	case ecl.Members:
		if err := x.haveMembers(e.Of); err != nil {
			return "", err
		}
		a := x.alias()
		of, err := x.in(e.Of, a+".refset")
		return fmt.Sprintf("EXISTS (SELECT FROM member_l%[2]d %[1]s WHERE %[1]s.concept = %[3]s AND %[4]s)", a, x.v.LoadID, id, of), err
	case ecl.Compound:
		return join(e.Op, e.Parts, func(p ecl.Expr) (string, error) { return x.in(p, id) })
	case ecl.Refined:
		of, err := x.in(e.Of, id)
		if err != nil {
			return "", err
		}
		by, err := x.has(e.By, id)
		return "(" + of + " AND " + by + ")", err
	}
	return "", fmt.Errorf("unknown expression %T", e)
}

func join[T any](op string, parts []T, one func(T) (string, error)) (string, error) {
	if op == "MINUS" {
		op = "AND NOT"
	}
	var all []string
	for _, p := range parts {
		s, err := one(p)
		if err != nil {
			return "", err
		}
		all = append(all, "("+s+")")
	}
	return "(" + strings.Join(all, " "+op+" ") + ")", nil
}

func (x *eclBuilder) walk(e ecl.Walk, id string) (string, error) {
	op, one := strings.CutSuffix(e.Op, "!")
	self := len(op) == 2
	if e.Of == (ecl.Any{}) {
		if self {
			return "true", nil
		}
		one = true // who has something above it also has a parent
	}
	// here is the side of id, there the other one.
	table, here, there := "above", "concept", "ancestor"
	if one {
		table, here, there = "parent", "child", "parent"
	}
	if op[0] == '>' {
		here, there = there, here
	}
	a := x.alias()
	of, err := x.in(e.Of, a+"."+there)
	if err != nil {
		return "", err
	}
	if !self && !one { // each concept is also above itself in this table
		of = fmt.Sprintf("%[1]s.ancestor <> %[1]s.concept AND %[2]s", a, of)
	}
	s := fmt.Sprintf("EXISTS (SELECT FROM %[2]s_l%[3]d %[1]s WHERE %[1]s.%[4]s = %[5]s AND %[6]s)", a, table, x.v.LoadID, here, id, of)
	if self && one {
		of, err = x.in(e.Of, id)
		s = "(" + of + " OR " + s + ")"
	}
	return s, err
}

// haveMembers makes sure that reference sets are loaded. One without members can also be one that is
// not in the files, and then nobody can say who is not in it.
func (x *eclBuilder) haveMembers(e ecl.Expr) error {
	of, err := x.in(e, "c.id")
	if err != nil {
		return err
	}
	if _, single := e.(ecl.Concept); !single {
		root, err := x.b.t.find(x.v, "code = $3", refsets)
		if err != nil {
			return err
		}
		of += fmt.Sprintf(" AND NOT c.inactive AND NOT EXISTS (SELECT FROM parent_l%d p WHERE p.parent = c.id)", x.v.LoadID)
		if root != nil {
			of += fmt.Sprintf(" AND EXISTS (SELECT FROM above_l%d a WHERE a.ancestor = %d AND a.concept = c.id)", x.v.LoadID, root.ID)
		}
	}
	var lacks bool
	err = x.b.t.row(fmt.Sprintf("SELECT EXISTS (SELECT FROM concept_l%[1]d c WHERE %[2]s AND NOT EXISTS (SELECT FROM member_l%[1]d m WHERE m.refset = c.id))", x.v.LoadID, of)).Scan(&lacks)
	if err == nil && lacks {
		err = notKnown("the ECL expression uses a reference set that has no members in the loaded release")
	}
	return err
}

// has returns the condition that the concept in id has the relationships of r.
func (x *eclBuilder) has(r ecl.Refinement, id string) (string, error) {
	switch r := r.(type) {
	case ecl.Attribute:
		a := x.alias()
		is, err := x.is(r, a)
		return fmt.Sprintf("EXISTS (SELECT FROM relation_l%[2]d %[1]s WHERE %[1]s.source = %[3]s AND %[4]s)", a, x.v.LoadID, id, is), err
	case ecl.Several:
		return join(r.Op, r.Parts, func(p ecl.Refinement) (string, error) { return x.has(p, id) })
	case ecl.Group:
		return x.group(r.Of, id)
	}
	return "", fmt.Errorf("unknown refinement %T", r)
}

// is returns the condition that the relationship a is the one that r asks for.
func (x *eclBuilder) is(r ecl.Attribute, a string) (string, error) {
	if r.Name == (ecl.Concept{ID: "116680003"}) {
		return "", unsupported("the ECL expression has |Is a| as an attribute, which this server does not support; use < or <! instead")
	}
	name, err := x.in(r.Name, a+".type")
	if err != nil {
		return "", err
	}
	value, err := x.in(r.Value, a+".target")
	if r.Not {
		value = "NOT (" + value + ")"
	}
	return fmt.Sprintf("%s.target IS NOT NULL AND %s AND %s", a, name, value), err // the others have a number or text
}

// group returns the condition that the concept in id has one group in which r is true. A relationship
// with group 0 is not grouped, and counts as a group of its own.
func (x *eclBuilder) group(r ecl.Refinement, id string) (string, error) {
	s, several := r.(ecl.Several)
	if several && s.Op == "OR" {
		return join("OR", s.Parts, func(p ecl.Refinement) (string, error) { return x.group(p, id) })
	}
	// g stands for its group. If it can be the relationship of the first attribute, there is less to look at.
	g := x.alias()
	first, rest := "true", []ecl.Refinement{r}
	if several {
		rest = s.Parts
	}
	if i := slices.IndexFunc(rest, func(p ecl.Refinement) bool { _, ok := p.(ecl.Attribute); return ok }); i >= 0 {
		var err error
		if first, err = x.is(rest[i].(ecl.Attribute), g); err != nil {
			return "", err
		}
		rest = slices.Delete(slices.Clone(rest), i, i+1)
	}
	for _, p := range rest {
		one, err := x.inGroup(p, g)
		if err != nil {
			return "", err
		}
		first += " AND " + one
	}
	return fmt.Sprintf("EXISTS (SELECT FROM relation_l%[2]d %[1]s WHERE %[1]s.source = %[3]s AND %[4]s)", g, x.v.LoadID, id, first), nil
}

func (x *eclBuilder) inGroup(r ecl.Refinement, g string) (string, error) {
	switch r := r.(type) {
	case ecl.Several:
		return join(r.Op, r.Parts, func(p ecl.Refinement) (string, error) { return x.inGroup(p, g) })
	case ecl.Attribute:
		alone, err := x.is(r, g)
		if err != nil {
			return "", err
		}
		a := x.alias()
		other, err := x.is(r, a)
		return fmt.Sprintf("CASE WHEN %[1]s.grp = 0 THEN %[2]s ELSE EXISTS (SELECT FROM relation_l%[4]d %[3]s WHERE %[3]s.source = %[1]s.source AND %[3]s.grp = %[1]s.grp AND %[5]s) END",
			g, alone, a, x.v.LoadID, other), err
	}
	return "", fmt.Errorf("unknown refinement %T in a group", r)
}
