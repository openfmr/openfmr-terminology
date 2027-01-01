package answer

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr-terminology/internal/ecl"
	"github.com/openfmr/openfmr-terminology/internal/words"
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
	last int  // number of the last alias
	size *int // how many parts there are, also in questions of their own
	// named has the concepts that were found for filters on names, as an argument.
	named map[string]string
	// full has the sets of reference sets that are known to have members, also in questions of their own.
	full map[string]bool
}

// apart returns a builder for a question of its own, because an argument must be used where it is given.
func (x *eclBuilder) apart() *eclBuilder {
	return &eclBuilder{b: &builder{t: x.b.t}, v: x.v, ids: x.ids, size: x.size, full: x.full, named: map[string]string{}}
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
	return b.eclOf(e, v)
}

func (b *builder) eclOf(e ecl.Expr, v Version) (string, error) {
	x, err := b.eclBuilder(e, v)
	if err != nil {
		return "", err
	}
	return x.in(e, "c.id")
}

// eclBuilder finds the concepts that an expression names.
func (b *builder) eclBuilder(e ecl.Expr, v Version) (*eclBuilder, error) {
	if v.URL != snomed || v.Hierarchy != "is-a" {
		return nil, unsupported("ECL is only for SNOMED CT")
	}
	x := &eclBuilder{b: b, v: v, ids: map[string]int32{}, size: &b.parts, full: map[string]bool{}, named: map[string]string{}}
	codes := map[string]bool{}
	collect(e, codes)
	var list []string
	for c := range codes {
		list = append(list, c)
	}
	rows, err := b.t.query(fmt.Sprintf("SELECT code, id FROM concept_l%d WHERE load_id = $1 AND version_id = $2 AND code = ANY($3)", v.LoadID), v.LoadID, v.ID, list)
	if err != nil {
		return nil, err
	}
	var code string
	var id int32
	if _, err := pgx.ForEachRow(rows, []any{&code, &id}, func() error { x.ids[code] = id; return nil }); err != nil {
		return nil, err
	}
	if len(x.ids) < len(codes) {
		return nil, notKnown("the ECL expression has a concept that is not in the loaded version of SNOMED CT")
	}
	return x, nil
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
	case ecl.Back:
		collect(e.Name, codes)
		collect(e.Value, codes)
	case ecl.Compare:
		collect(e.Name, codes)
	case ecl.Count:
		collect(e.Of, codes)
	case ecl.Edge:
		collect(e.Of, codes)
	case ecl.Dotted:
		collect(e.Of, codes)
		collect(e.Name, codes)
	case ecl.History:
		collect(e.Of, codes)
		collect(e.Sets, codes)
	case ecl.Filtered:
		collect(e.Of, codes)
		for _, f := range e.By {
			collect(f.Of, codes)
			for _, d := range f.Dialects {
				codes[d.ID] = true
			}
		}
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
	if *x.size++; *x.size > maxParts {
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
	case ecl.Edge:
		return x.edge(e, id)
	case ecl.Dotted:
		a := x.alias()
		of, err := x.in(e.Of, a+".source")
		if err != nil {
			return "", err
		}
		name, err := x.name(e.Name, a)
		return fmt.Sprintf("EXISTS (SELECT FROM relation_l%[2]d %[1]s WHERE %[1]s.target = %[3]s AND %[4]s AND %[5]s)", a, x.v.LoadID, id, name, of), err
	case ecl.Filtered:
		return x.filtered(e, id)
	case ecl.History:
		return x.history(e, id)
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
	key := fmt.Sprintf("%#v", e)
	if x.full[key] { // else ^ inside ^ would ask the same again and again
		return nil
	}
	full := x.full
	x = x.apart()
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
	err = x.b.t.row(fmt.Sprintf("SELECT EXISTS (SELECT FROM concept_l%[1]d c WHERE %[2]s AND NOT EXISTS (SELECT FROM member_l%[1]d m WHERE m.refset = c.id))", x.v.LoadID, of), x.b.args...).Scan(&lacks)
	if err == nil && lacks {
		err = notKnown("the ECL expression uses a reference set that has no members in the loaded release")
	}
	full[key] = err == nil
	return err
}

// has returns the condition that the concept in id has the relationships of r.
func (x *eclBuilder) has(r ecl.Refinement, id string) (string, error) {
	switch r := r.(type) {
	case ecl.Attribute, ecl.Compare, ecl.Back:
		a := x.alias()
		is, err := x.is(r, a)
		return fmt.Sprintf("EXISTS (SELECT FROM relation_l%[2]d %[1]s WHERE %[1]s.%[5]s = %[3]s AND %[4]s)", a, x.v.LoadID, id, is, side(r)), err
	case ecl.Several:
		return join(r.Op, r.Parts, func(p ecl.Refinement) (string, error) { return x.has(p, id) })
	case ecl.Group:
		return x.group(r.Of, id)
	case ecl.Count:
		if s, done, err := often(r, func() (string, error) { return x.has(r.Of, id) }); done {
			return s, err
		}
		a := x.alias()
		if g, ok := r.Of.(ecl.Group); ok {
			in, err := x.inGroup(g.Of, a)
			if err != nil {
				return "", err
			}
			counts, err := x.counts(g.Of, a)
			return fmt.Sprintf("(SELECT count(DISTINCT %[1]s.grp) FILTER (WHERE %[1]s.grp > 0) + count(*) FILTER (WHERE %[1]s.grp = 0) FROM relation_l%[2]d %[1]s WHERE %[1]s.source = %[3]s AND %[4]s AND %[6]s) %[5]s",
				a, x.v.LoadID, id, in, between(r), counts), err
		}
		is, err := x.is(r.Of, a)
		return fmt.Sprintf("(SELECT count(*) FROM relation_l%[2]d %[1]s WHERE %[1]s.%[5]s = %[3]s AND %[4]s) %[6]s", a, x.v.LoadID, id, is, side(r.Of), between(r)), err
	}
	return "", fmt.Errorf("unknown refinement %T", r)
}

// side is the end of a relationship at which the concept is that a refinement is about.
func side(r ecl.Refinement) string {
	if _, back := r.(ecl.Back); back {
		return "target"
	}
	return "source"
}

// often answers the numbers for which nothing has to be counted.
func often(c ecl.Count, once func() (string, error)) (s string, done bool, err error) {
	switch {
	case c.Min == 0 && c.Max < 0:
		return "true", true, nil
	case c.Min == 1 && c.Max < 0:
		s, err = once()
		return s, true, err
	case c.Max == 0:
		s, err = once()
		return "NOT " + s, true, err
	}
	return "", false, nil
}

func between(c ecl.Count) string {
	if c.Max < 0 {
		return fmt.Sprintf(">= %d", c.Min)
	}
	return fmt.Sprintf("BETWEEN %d AND %d", c.Min, c.Max)
}

// name returns the condition that the relationship a has a type in e.
func (x *eclBuilder) name(e ecl.Expr, a string) (string, error) {
	if e == (ecl.Concept{ID: "116680003"}) {
		return "", unsupported("the ECL expression has |Is a| as an attribute, which this server does not support; use < or <! instead")
	}
	return x.in(e, a+".type")
}

// is returns the condition that the relationship a is the one that r asks for. It is never unknown.
func (x *eclBuilder) is(r ecl.Refinement, a string) (string, error) {
	var of ecl.Expr
	var value string
	switch r := r.(type) {
	case ecl.Attribute:
		in, err := x.in(r.Value, a+".target")
		if err != nil {
			return "", err
		}
		if r.Not {
			in = "NOT (" + in + ")"
		}
		of, value = r.Name, a+".target IS NOT NULL AND "+in // the others have a number or text
	case ecl.Back:
		in, err := x.in(r.Value, a+".source")
		if err != nil {
			return "", err
		}
		if r.Not {
			in = "NOT (" + in + ")"
		}
		of, value = r.Name, in
	case ecl.Compare:
		if slices.ContainsFunc(r.Texts, func(t ecl.Term) bool { return t.Kind == "wild" && beyondASCII(t) }) {
			return "", unsupported("the ECL expression has wild: with letters such as é for the text of an attribute, which this server does not support")
		}
		of, value = r.Name, x.compare(r, a+".value")
	default:
		return "", fmt.Errorf("unknown attribute %T", r)
	}
	name, err := x.name(of, a)
	return name + " AND " + value, err
}

// compare returns the condition on a value as the files of SNOMED CT write it: #5, "text" or true. A
// value of another kind is never what someone asks for, also not with !=.
func (x *eclBuilder) compare(c ecl.Compare, value string) string {
	arg := func(v string) string { return x.b.arg(v) + "::text" }
	switch {
	case c.Number != "":
		return fmt.Sprintf(`coalesce(CASE WHEN %[1]s ~ '^#[+-]?[0-9]+([.][0-9]+)?$' THEN substr(%[1]s, 2)::numeric END %[2]s %[3]s::numeric, false)`, value, sqlOp(c.Op), arg(c.Number))
	case c.Bool != "":
		return fmt.Sprintf("coalesce(CASE WHEN lower(%[1]s) IN ('true', 'false') THEN lower(%[1]s) END %[2]s %[3]s, false)", value, sqlOp(c.Op), arg(c.Bool))
	}
	text := fmt.Sprintf("CASE WHEN %[1]s LIKE '\"%%' THEN substr(%[1]s, 2, length(%[1]s) - 2) END", value)
	var any []string
	for _, t := range c.Texts {
		switch t.Kind {
		case "wild":
			any = append(any, text+" ILIKE "+arg(like(t.Text)))
		default:
			any = append(any, text+" = "+arg(t.Text))
		}
	}
	s := "(" + strings.Join(any, " OR ") + ")"
	if c.Op == "!=" {
		s = "NOT " + s
	}
	return "coalesce(" + s + ", false)"
}

func sqlOp(op string) string {
	if op == "!=" {
		return "<>"
	}
	return op
}

// like turns a text in which * stands for anything into a pattern for LIKE.
func like(wild string) string {
	var b strings.Builder
	for i := 0; i < len(wild); i++ {
		c := wild[i]
		if c == '*' {
			b.WriteByte('%')
			continue
		}
		if c == '\\' && i+1 < len(wild) {
			i++
			c = wild[i]
		}
		if strings.IndexByte(`%_\`, c) >= 0 {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	return b.String()
}

// group returns the condition that the concept in id has one group in which r is true. A relationship
// with group 0 is not grouped. It counts as a group of its own, but only if it is something that r asks
// for: what it lacks says nothing about groups.
func (x *eclBuilder) group(r ecl.Refinement, id string) (string, error) {
	s, several := r.(ecl.Several)
	if several && s.Op == "OR" && !lacking(r) {
		return join("OR", s.Parts, func(p ecl.Refinement) (string, error) { return x.group(p, id) })
	}
	// g stands for its group. If it can be the relationship of the first attribute, there is less to look at.
	g := x.alias()
	first, rest := "true", []ecl.Refinement{r}
	if several && s.Op == "AND" {
		rest = s.Parts
	}
	if i := slices.IndexFunc(rest, single); i >= 0 {
		var err error
		if first, err = x.is(rest[i], g); err != nil {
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
	counts, err := x.counts(r, g)
	return fmt.Sprintf("EXISTS (SELECT FROM relation_l%[2]d %[1]s WHERE %[1]s.source = %[3]s AND %[4]s AND %[5]s)", g, x.v.LoadID, id, first, counts), err
}

// lacking reports whether r can be true for a group that has nothing of what it names, as with [0..1].
func lacking(r ecl.Refinement) bool {
	switch r := r.(type) {
	case ecl.Count:
		return r.Min == 0
	case ecl.Several:
		return slices.ContainsFunc(r.Parts, lacking)
	}
	return false
}

// counts returns the condition that the relationship g is in a group, or is something that r asks for.
func (x *eclBuilder) counts(r ecl.Refinement, g string) (string, error) {
	if !lacking(r) {
		return "true", nil
	}
	any := []string{g + ".grp > 0"}
	var add func(r ecl.Refinement) error
	add = func(r ecl.Refinement) error {
		switch r := r.(type) {
		case ecl.Count:
			return add(r.Of)
		case ecl.Several:
			for _, p := range r.Parts {
				if err := add(p); err != nil {
					return err
				}
			}
			return nil
		}
		is, err := x.is(r, g)
		any = append(any, "("+is+")")
		return err
	}
	err := add(r)
	return "(" + strings.Join(any, " OR ") + ")", err
}

// single reports whether r asks for one relationship.
func single(r ecl.Refinement) bool {
	switch r.(type) {
	case ecl.Attribute, ecl.Compare:
		return true
	}
	return false
}

// inGroup returns the condition that r is true in the group of the relationship g.
func (x *eclBuilder) inGroup(r ecl.Refinement, g string) (string, error) {
	// split asks differently if g has no group: then it is alone.
	split := func(r ecl.Refinement, alone, others string) (string, error) {
		one, err := x.is(r, g)
		if err != nil {
			return "", err
		}
		a := x.alias()
		other, err := x.is(r, a)
		from := fmt.Sprintf("FROM relation_l%[3]d %[2]s WHERE %[2]s.source = %[1]s.source AND %[2]s.grp = %[1]s.grp AND %[4]s", g, a, x.v.LoadID, other)
		return fmt.Sprintf("CASE WHEN %s.grp = 0 THEN %s ELSE %s END", g, strings.Replace(alone, "ONE", "("+one+")", 1), strings.Replace(others, "FROM", from, 1)), err
	}
	switch r := r.(type) {
	case ecl.Several:
		return join(r.Op, r.Parts, func(p ecl.Refinement) (string, error) { return x.inGroup(p, g) })
	case ecl.Attribute, ecl.Compare:
		return split(r, "ONE", "EXISTS (SELECT FROM)")
	case ecl.Count:
		if s, done, err := often(r, func() (string, error) { s, err := x.inGroup(r.Of, g); return "(" + s + ")", err }); done {
			return s, err
		}
		return split(r.Of, "(CASE WHEN ONE THEN 1 ELSE 0 END) "+between(r), "(SELECT count(*) FROM) "+between(r))
	}
	return "", fmt.Errorf("unknown refinement %T in a group", r)
}

// edge returns the condition that the concept in id is in a set, and nothing of the set is above or
// below it.
func (x *eclBuilder) edge(e ecl.Edge, id string) (string, error) {
	here, there := "concept", "ancestor"
	if e.Op == "!!<" {
		here, there = there, here
	}
	a := x.alias()
	if e.Of == (ecl.Any{}) {
		one := map[string]string{"!!>": "child", "!!<": "parent"}[e.Op]
		return fmt.Sprintf("NOT EXISTS (SELECT FROM parent_l%[2]d %[1]s WHERE %[1]s.%[3]s = %[4]s)", a, x.v.LoadID, one, id), nil
	}
	in, err := x.in(e.Of, id)
	if err != nil {
		return "", err
	}
	other, err := x.in(e.Of, a+"."+there)
	return fmt.Sprintf("(%[5]s AND NOT EXISTS (SELECT FROM above_l%[2]d %[1]s WHERE %[1]s.%[3]s = %[6]s AND %[1]s.ancestor <> %[1]s.concept AND %[4]s))", a, x.v.LoadID, here, other, in, id), err
}

// recent makes sure that the release was loaded with the dates and the history of its concepts.
func (x *eclBuilder) recent() error {
	if !slices.Contains(x.v.Properties, "effectiveTime") {
		return notKnown("this release was loaded before this server could answer that; load it again")
	}
	return nil
}

// These reference sets say what took the place of an old concept. ECL has names for some of them.
const allHistory = "900000000000522004" // everything under it is one of them

var history = map[string][]string{
	"MIN": {"900000000000527005"},
	"MOD": {"900000000000527005", "900000000000526001", "900000000000528000", "1186924009"},
}

func (x *eclBuilder) history(e ecl.History, id string) (string, error) {
	if err := x.recent(); err != nil {
		return "", err
	}
	if !slices.ContainsFunc(x.v.Properties, func(p string) bool { return strings.Trim(p, "0123456789") == "" }) {
		return "", notKnown("the loaded release does not say what took the place of old concepts")
	}
	in, err := x.in(e.Of, id)
	if err != nil {
		return "", err
	}
	p, set, now := x.alias(), x.alias(), x.alias()
	sets := ""
	switch {
	case e.Sets != nil:
		sets, err = x.in(e.Sets, set+".id")
	case e.Profile == "MAX":
		root, err := x.b.t.find(x.v, "code = $3", allHistory)
		if err != nil {
			return "", err
		}
		if root == nil {
			return "", notKnown("the loaded release does not say which reference sets are about old concepts")
		}
		a := x.alias()
		sets = fmt.Sprintf("EXISTS (SELECT FROM above_l%[2]d %[1]s WHERE %[1]s.ancestor = %[3]d AND %[1]s.concept = %[4]s.id)", a, x.v.LoadID, root.ID, set)
	default:
		sets = fmt.Sprintf("%s.code = ANY(%s)", set, x.b.arg(history[e.Profile]))
	}
	if err != nil {
		return "", err
	}
	of, err := x.in(e.Of, now+".id")
	return fmt.Sprintf(`(%[1]s OR EXISTS (SELECT FROM property_l%[2]d %[3]s JOIN concept_l%[2]d %[4]s ON %[4]s.version_id = %[9]d AND %[4]s.code = %[3]s.code
		JOIN concept_l%[2]d %[5]s ON %[5]s.version_id = %[9]d AND %[5]s.code = %[3]s.value WHERE %[3]s.concept = %[6]s AND %[7]s AND %[8]s))`,
		in, x.v.LoadID, p, set, now, id, sets, of, x.v.ID), err
}

func (x *eclBuilder) filtered(e ecl.Filtered, id string) (string, error) {
	of, err := x.in(e.Of, id)
	if err != nil {
		return "", err
	}
	all := []string{of}
	if e.Names {
		one, err := x.names(e, id)
		return "(" + of + " AND " + one + ")", err
	}
	for _, f := range e.By {
		one, err := x.concept(f, id)
		if err != nil {
			return "", err
		}
		all = append(all, one)
	}
	return "(" + strings.Join(all, " AND ") + ")", nil
}

// concept returns the condition that a filter is true for the concept in id.
func (x *eclBuilder) concept(f ecl.Filter, id string) (string, error) {
	a, not := x.alias(), ""
	if f.Op == "!=" {
		not = "NOT "
	}
	property := func(name, condition string) string {
		return fmt.Sprintf("EXISTS (SELECT FROM property_l%[2]d %[1]s WHERE %[1]s.concept = %[3]s AND %[1]s.code = '%[4]s' AND %[5]s)", a, x.v.LoadID, id, name, condition)
	}
	switch f.Field {
	case "active":
		if (f.Words[0] == "true") == (f.Op == "=") {
			not = "NOT "
		} else {
			not = ""
		}
		return fmt.Sprintf("EXISTS (SELECT FROM concept_l%[2]d %[1]s WHERE %[1]s.id = %[3]s AND %[4]s%[1]s.inactive)", a, x.v.LoadID, id, not), nil
	case "definitionStatus":
		var values []string
		for _, w := range f.Words {
			values = append(values, map[string]string{"primitive": "false", "defined": "true"}[w])
		}
		return not + property("sufficientlyDefined", a+".value = ANY("+x.b.arg(values)+")"), nil
	case "moduleId":
		m := x.alias()
		in, err := x.in(f.Of, m+".id")
		return not + property("moduleId", fmt.Sprintf("EXISTS (SELECT FROM concept_l%[2]d %[1]s WHERE %[1]s.version_id = %[3]d AND %[1]s.code = %[4]s.value AND %[5]s)", m, x.v.LoadID, x.v.ID, a, in)), err
	case "effectiveTime":
		if err := x.recent(); err != nil {
			return "", err
		}
		// Dates are 8 digits, so they are in order as texts too.
		if f.Op == "=" || f.Op == "!=" {
			return not + property("effectiveTime", a+".value = ANY("+x.b.arg(f.Words)+")"), nil
		}
		if len(f.Words) > 1 {
			return "", unsupported("the ECL expression compares with several dates, which this server does not support")
		}
		return property("effectiveTime", fmt.Sprintf(`%s.value COLLATE "C" %s %s::text`, a, f.Op, x.b.arg(f.Words[0]))), nil
	}
	return "", fmt.Errorf("unknown filter %q", f.Field)
}

// maxNames is how many names one filter may look at one by one.
const maxNames = 100_000

// names returns the condition that the concept in id has a name for which all filters are true.
func (x *eclBuilder) names(e ecl.Filtered, id string) (string, error) {
	key := fmt.Sprintf("%#v", e)
	if arg, ok := x.named[key]; ok {
		return id + " = ANY(" + arg + ")", nil
	}
	// The words of names are split here and not in PostgreSQL. So without them, it is one condition, and
	// with them, a question of its own finds the concepts first.
	if !slices.ContainsFunc(e.By, byOne) {
		a := x.alias()
		is, err := x.ofName(e.By, a)
		return fmt.Sprintf("EXISTS (SELECT FROM name_l%[2]d %[1]s WHERE %[1]s.concept = %[3]s AND %[4]s)", a, x.v.LoadID, id, is), err
	}
	y := x.apart()
	of, err := y.in(e.Of, "n.concept")
	if err != nil {
		return "", err
	}
	is, err := y.ofName(e.By, "n")
	if err != nil {
		return "", err
	}
	where := of + " AND " + is
	var check []func(string) bool
	for _, f := range e.By {
		if !byOne(f) {
			continue
		}
		one, query, err := matcher(f)
		if err != nil {
			return "", err
		}
		check = append(check, one)
		if query != "" && x.v.Searchable { // definitions are not in the table for searching
			where += fmt.Sprintf(" AND (n.kind = '%s' OR n.concept IN (SELECT concept FROM search_l%d WHERE words @@ %s::text::tsquery))", snomedDefinition, x.v.LoadID, y.b.arg(query))
		}
	}
	rows, err := x.b.t.query(fmt.Sprintf("SELECT n.concept, n.value FROM name_l%d n WHERE %s LIMIT %d", x.v.LoadID, where, maxNames+1), y.b.args...)
	if err != nil {
		return "", err
	}
	ids, seen := []int32{}, 0
	var concept int32
	var text string
	_, err = pgx.ForEachRow(rows, []any{&concept, &text}, func() error {
		seen++
		if !slices.ContainsFunc(check, func(fits func(string) bool) bool { return !fits(text) }) {
			ids = append(ids, concept)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if seen > maxNames {
		return "", &Problem{422, "too-costly", "a filter of the ECL expression has to look at too many names; ask for fewer concepts or for a longer text", ""}
	}
	slices.Sort(ids)
	arg := x.b.arg(slices.Compact(ids)) + "::int[]"
	x.named[key] = arg
	return id + " = ANY(" + arg + ")", nil
}

// byOne reports whether a filter on texts has to look at each name here. PostgreSQL may not know the
// capital form of letters such as é.
func byOne(f ecl.Filter) bool {
	return slices.ContainsFunc(f.Terms, func(t ecl.Term) bool { return t.Kind == "match" || beyondASCII(t) })
}

func beyondASCII(t ecl.Term) bool {
	return strings.ContainsFunc(t.Text, func(r rune) bool { return r >= 0x80 })
}

// matcher returns a function that says whether a name fits a filter on texts, and a question for the
// table for searching that finds at least all concepts with such a name, or "".
func matcher(f ecl.Filter) (fits func(string) bool, query string, err error) {
	var any []func(string) bool
	var queries []string
	for _, t := range f.Terms {
		if t.Kind == "wild" {
			pattern, err := regexp.Compile("(?is)^(?:" + wildPattern(t.Text) + ")$")
			if err != nil {
				return nil, "", unsupported("the ECL expression has a text with * that this server can't use")
			}
			any, queries = append(any, pattern.MatchString), append(queries, "")
			continue
		}
		want := words.Split(t.Text)
		if len(want) == 0 {
			return nil, "", unsupported("the ECL expression has a text without letters or numbers")
		}
		queries = append(queries, "("+words.Query(want)+")")
		any = append(any, func(name string) bool {
			have := words.All(name)
			return !slices.ContainsFunc(want, func(w string) bool {
				return !slices.ContainsFunc(have, func(h string) bool { return strings.HasPrefix(h, w) })
			})
		})
	}
	yes := func(name string) bool {
		return slices.ContainsFunc(any, func(fits func(string) bool) bool { return fits(name) })
	}
	if f.Op == "!=" {
		return func(name string) bool { return !yes(name) }, "", nil
	}
	if !slices.Contains(queries, "") {
		query = strings.Join(queries, " | ")
	}
	return yes, query, nil
}

func wildPattern(wild string) string {
	var b strings.Builder
	for i := 0; i < len(wild); i++ {
		switch {
		case wild[i] == '*':
			b.WriteString(".*")
		case wild[i] == '\\' && i+1 < len(wild):
			i++
			b.WriteString(regexp.QuoteMeta(wild[i : i+1]))
		case wild[i] < 0x80:
			b.WriteString(regexp.QuoteMeta(wild[i : i+1]))
		default:
			b.WriteByte(wild[i])
		}
	}
	return b.String()
}

// ofName returns the condition that the filters are true for the name a, without those that matcher is
// for.
func (x *eclBuilder) ofName(filters []ecl.Filter, a string) (string, error) {
	all := []string{"true"}
	for _, f := range filters {
		one := ""
		switch f.Field {
		case "active": // only these are loaded
			continue
		case "term":
			if byOne(f) {
				continue
			}
			var any []string
			for _, t := range f.Terms {
				any = append(any, a+".value ILIKE "+x.b.arg(like(t.Text))+"::text")
			}
			one = "(" + strings.Join(any, " OR ") + ")"
		case "language":
			one = "lower(" + a + ".language) = ANY(" + x.b.arg(f.Words) + ")"
		case "type":
			var kinds []string
			for _, w := range f.Words {
				kinds = append(kinds, map[string]string{"syn": snomedSynonym, "fsn": snomedFullName, "def": snomedDefinition}[w])
			}
			one = a + ".kind = ANY(" + x.b.arg(kinds) + ")"
		case "typeId":
			k := x.alias()
			in, err := x.in(f.Of, k+".id")
			if err != nil {
				return "", err
			}
			one = fmt.Sprintf("EXISTS (SELECT FROM concept_l%[2]d %[1]s WHERE %[1]s.version_id = %[3]d AND %[1]s.code = %[4]s.kind AND %[5]s)", k, x.v.LoadID, x.v.ID, a, in)
		case "dialectId":
			var any []string
			for _, d := range f.Dialects {
				var there bool
				if err := x.b.t.row(fmt.Sprintf("SELECT EXISTS (SELECT FROM name_l%d WHERE $1 = ANY(preferred) OR $1 = ANY(acceptable))", x.v.LoadID), d.ID).Scan(&there); err != nil {
					return "", err
				}
				if !there {
					return "", notKnown("the ECL expression uses a language reference set that has no names in the loaded release")
				}
				set := x.b.arg(d.ID) + "::text"
				if d.Use != "acceptable" {
					any = append(any, fmt.Sprintf("coalesce(%s = ANY(%s.preferred), false)", set, a))
				}
				if d.Use != "preferred" {
					any = append(any, fmt.Sprintf("coalesce(%s = ANY(%s.acceptable), false)", set, a))
				}
			}
			one = "(" + strings.Join(any, " OR ") + ")"
		default:
			return "", fmt.Errorf("unknown filter %q", f.Field)
		}
		if f.Op == "!=" {
			one = "NOT " + one
		}
		all = append(all, one)
	}
	return "(" + strings.Join(all, " AND ") + ")", nil
}
