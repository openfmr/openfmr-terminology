package answer

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr-terminology/internal/ecl"
	"github.com/openfmr/openfmr-terminology/internal/expression"
	"github.com/openfmr/openfmr-terminology/internal/source"
)

// SNOMED CT allows codes that are made of several codes, such as a disease with the place where it is.
// The rules for them are in its files. That something is under something else can be shown by comparing
// what is known about both. That it is not can't be shown this way, so then the answer is "not known".

const (
	attributes = "410662002" // everything under it can be an attribute
	maxSteps   = 2000        // questions to the database for one answer
)

// made is a code that is made of several codes, all of which exist.
type made struct {
	*expression.Expression
	t     *Tx
	v     Version
	parts map[string]*Concept
	facts *facts
}

// facts remembers what the database said about single concepts.
type facts struct {
	steps   int
	above   map[int32]map[int32]bool // also itself
	parents map[int32][]int32
	groups  map[int32][][]fact
	defined map[int32]bool
	proving map[[2]any]bool
}

// fact is one attribute. literal is as in the files, or "".
type fact struct {
	name    int32
	value   *expression.Expression
	literal string
}

// make reads a code that is not just a number. It returns nil if there certainly is no such code.
func (t *Tx) make(v Version, named bool, code string) (*Concept, error) {
	e, err := expression.Parse(code)
	if errors.Is(err, expression.ErrInvalid) {
		return nil, nil
	}
	if err != nil {
		return nil, unsupported("the code is made of several codes that are nested too deeply")
	}
	m := &made{Expression: e, t: t, v: v, parts: map[string]*Concept{}, facts: &facts{above: map[int32]map[int32]bool{},
		parents: map[int32][]int32{}, groups: map[int32][][]fact{}, defined: map[int32]bool{}, proving: map[[2]any]bool{}}}
	inactive := false
	var doubt error
	for _, one := range e.Codes() {
		c, err := t.lookup(v, named, one)
		var p *Problem
		if errors.As(err, &p) {
			doubt = err
			continue
		}
		if err != nil || c == nil {
			return nil, err
		}
		m.parts[one] = c
		inactive = inactive || c.Inactive
	}
	if doubt != nil {
		return nil, doubt
	}
	if one := e.Plain(); one != "" { // only a name after it, or spaces
		return m.parts[one], nil
	}
	if inactive {
		return nil, notKnown("the code is made with one that is no longer active, and the rules for codes made of several codes are only for active ones")
	}
	if ok, err := m.allowed(); err != nil {
		return nil, err
	} else if !ok {
		return nil, t.elsewhere(v, named, code)
	}
	return &Concept{ID: -1, Code: code, Display: e.Named(func(c string) string { return m.parts[c].Display }), made: m}, nil
}

// elsewhere returns a problem if the rules of another loaded version may allow the code. That matters if
// nobody named a version.
func (t *Tx) elsewhere(v Version, named bool, code string) error {
	if named {
		return nil
	}
	list, err := t.Versions(v.URL)
	if err != nil {
		return err
	}
	for _, other := range list {
		if other.ID == v.ID {
			continue
		}
		c, err := t.make(other, true, code)
		var p *Problem
		if err != nil && !errors.As(err, &p) {
			return err
		}
		if c != nil || err != nil {
			return notKnown("the rules of the version that answers when none is named don't allow the code, but another loaded one may; name the version")
		}
	}
	return nil
}

// display writes the code with the names of all its parts.
func (m *made) display(languages []string) (string, error) {
	var ids []int32
	for _, c := range m.parts {
		ids = append(ids, c.ID)
	}
	names, err := m.t.names(m.v, ids)
	return m.Named(func(code string) string {
		c := m.parts[code]
		return display(m.v, c.Display, names[c.ID], languages)
	}), err
}

// allowed checks the rules. Without an attribute there is nothing to check.
func (m *made) allowed() (bool, error) {
	if len(m.Codes()) == len(m.Focus) && len(m.Groups) == 0 {
		return true, nil
	}
	var rules *source.Rules
	if err := m.t.row("SELECT rules FROM version WHERE id = $1", m.v.ID).Scan(&rules); err != nil {
		return false, err
	}
	if rules == nil {
		return false, notKnown("the loaded release does not have the rules for codes that are made of several codes, or it was loaded before this server could read them")
	}
	c := &checker{made: m, rules: rules, is: map[string]truth{}}
	answer, err := c.expression(m.Expression)
	switch {
	case err != nil:
		return false, err
	case answer == no && m.v.Content != "complete":
		return false, notKnown("the code is made of several codes, and not all of this code system is loaded, so nobody can say whether they may be together")
	case answer == maybe:
		return false, notKnown("the code is made of several codes, and the rules in the loaded release don't say whether they may be together")
	}
	return answer == yes, nil
}

// truth is an answer that can be open.
type truth int

const (
	no truth = iota
	maybe
	yes
)

func sure(b bool) truth {
	if b {
		return yes
	}
	return no
}

type checker struct {
	*made
	rules *source.Rules
	is    map[string]truth
}

// matches answers whether a concept is one of those that an ECL expression describes.
func (c *checker) matches(text, code string) (truth, error) {
	key := code + " " + text
	if have, ok := c.is[key]; ok {
		return have, nil
	}
	answer := maybe
	e, err := parseECL(text)
	if err == nil {
		answer, err = c.among(e, c.parts[code].ID)
	}
	var p *Problem
	if errors.As(err, &p) {
		answer, err = maybe, nil
	}
	c.is[key] = answer
	return answer, err
}

// among asks for each part of an OR, because one with a concept that is not in this release does not
// make the others unknown.
func (c *checker) among(e ecl.Expr, id int32) (truth, error) {
	if or, ok := e.(ecl.Compound); ok && or.Op == "OR" {
		best := no
		for _, p := range or.Parts {
			one, err := c.among(p, id)
			if err != nil {
				return maybe, err
			}
			best = max(best, one)
		}
		return best, nil
	}
	b := &builder{t: c.t}
	condition, err := b.eclOf(e, c.v)
	var p *Problem
	if errors.As(err, &p) {
		return maybe, nil
	}
	if err != nil {
		return maybe, err
	}
	var in bool
	err = c.t.row(fmt.Sprintf("SELECT EXISTS (SELECT FROM concept_l%d c WHERE c.id = %d AND %s)", c.v.LoadID, id, condition), b.args...).Scan(&in)
	return sure(in), err
}

func (c *checker) domain(id string, e *expression.Expression) (truth, error) {
	text := c.rules.Domains[id]
	if text == "" {
		// The file with the exact domains is not in every release. A domain that is a reference set has
		// its members, and every other one what is under it.
		text = "<< " + id
		set, err := c.t.find(c.v, "code = $3", id)
		if err != nil || set == nil {
			return maybe, err
		}
		var members, under bool
		if err := c.t.row(fmt.Sprintf(`SELECT EXISTS (SELECT FROM member_l%[1]d WHERE refset = $1), EXISTS (SELECT FROM above_l%[1]d a JOIN concept_l%[1]d r ON r.id = a.ancestor
			WHERE a.concept = $1 AND r.version_id = $2 AND r.code = $3)`, c.v.LoadID), set.ID, c.v.ID, refsets).Scan(&members, &under); err != nil {
			return maybe, err
		}
		if members {
			text = "^ " + id
		} else if under {
			return maybe, nil
		}
	}
	best := no
	for _, f := range e.Focus {
		one, err := c.matches(text, f)
		if err != nil {
			return maybe, err
		}
		best = max(best, one)
	}
	return best, nil
}

// expression answers whether all rules are kept. One that is broken decides, also if others are open.
func (c *checker) expression(e *expression.Expression) (truth, error) {
	answer := yes
	often := map[string]int{}
	for _, g := range e.Groups {
		for _, a := range g.Attributes {
			often[a.Name]++
		}
	}
	for _, g := range e.Groups {
		inGroup := map[string]int{}
		for _, a := range g.Attributes {
			inGroup[a.Name]++
		}
		for _, a := range g.Attributes {
			one, err := c.attribute(e, a, !g.Open, often[a.Name], inGroup[a.Name])
			if err != nil {
				return maybe, err
			}
			if answer = min(answer, one); answer == no {
				return no, nil
			}
		}
	}
	return answer, nil
}

func (c *checker) attribute(e *expression.Expression, a expression.Attribute, grouped bool, often, inGroup int) (truth, error) {
	is, err := c.matches("< "+attributes, a.Name)
	if err != nil || is == no {
		return is, err
	}
	// It may be used if one rule allows it. A concept can be in several domains.
	where := maybe
	for i, u := range slices.DeleteFunc(slices.Clone(c.rules.Uses), func(u source.Use) bool { return u.Attribute != a.Name }) {
		if i == 0 {
			where = no
		}
		if grouped && !u.Grouped || u.Most >= 0 && often > u.Most || grouped && u.InGroup >= 0 && inGroup > u.InGroup {
			continue
		}
		one, err := c.domain(u.Domain, e)
		if err != nil {
			return maybe, err
		}
		where = max(where, one)
	}
	if where = min(where, is); where == no {
		return no, nil
	}
	value := maybe
	ranges := slices.DeleteFunc(slices.Clone(c.rules.Ranges), func(r source.Range) bool { return r.Attribute != a.Name })
	if slices.ContainsFunc(ranges, func(r source.Range) bool { return r.Expressions }) {
		ranges = slices.DeleteFunc(ranges, func(r source.Range) bool { return !r.Expressions })
	}
	for i, r := range ranges {
		if i == 0 {
			value = no
		}
		one, err := c.value(r.Values, a)
		if err != nil {
			return maybe, err
		}
		value = max(value, one)
	}
	if value == no || a.Value == nil {
		return min(where, value), nil
	}
	inner, err := c.expression(a.Value)
	return min(where, value, inner), err
}

var literalRange = regexp.MustCompile(`^\s*(dec|int|str|bool)\s*\((.*)\)\s*$`)

func (c *checker) value(allowed string, a expression.Attribute) (truth, error) {
	literal := literalRange.FindStringSubmatch(allowed)
	if (literal == nil) != (a.Value != nil) {
		return no, nil
	}
	if literal != nil {
		return inLiterals(literal[1], literal[2], a.Literal), nil
	}
	best := no
	for _, f := range a.Value.Focus {
		one, err := c.matches(allowed, f)
		if err != nil {
			return maybe, err
		}
		best = max(best, one)
	}
	if best == no && a.Value.Plain() == "" && strings.ContainsAny(allowed, ":{.") {
		best = maybe // what is special about the value can matter
	}
	return best, nil
}

var bounds = regexp.MustCompile(`^(>?)(?:#(-?[0-9.]+))?\.\.(<?)(?:#(-?[0-9.]+))?$`)

// inLiterals answers for ranges such as dec(>#0..), int(#1..#5) or str("a" "b").
func inLiterals(kind, allowed, literal string) truth {
	allowed = strings.TrimSpace(allowed)
	number := strings.HasPrefix(literal, "#")
	switch kind {
	case "bool":
		if literal != "true" && literal != "false" {
			return no
		}
		if allowed == "" {
			return yes
		}
		if allowed = strings.ToLower(allowed); allowed == "true" || allowed == "false" {
			return sure(allowed == literal)
		}
		return maybe
	case "str":
		if !strings.HasPrefix(literal, `"`) {
			return no
		}
		if allowed == "" || slices.Contains(strings.Fields(allowed), literal) {
			return yes
		}
		return maybe
	}
	if !number {
		return no
	}
	have, ok := new(big.Rat).SetString(literal[1:])
	if !ok {
		return maybe
	}
	if kind == "int" {
		if !have.IsInt() {
			return no
		}
		if strings.Contains(literal, ".") { // 2.0 is a whole number, but not written as one
			return maybe
		}
	}
	if allowed == "" {
		return yes
	}
	if b := bounds.FindStringSubmatch(allowed); b != nil {
		for i, open := range []string{b[1], b[3]} {
			text := b[2+2*i]
			if text == "" {
				if open != "" {
					return maybe
				}
				continue
			}
			end, ok := new(big.Rat).SetString(text)
			if !ok {
				return maybe
			}
			side := have.Cmp(end)
			if i == 1 {
				side = -side
			}
			if side < 0 || side == 0 && open != "" {
				return no
			}
		}
		return yes
	}
	found := no
	for _, one := range strings.Fields(allowed) {
		text, hash := strings.CutPrefix(one, "#")
		n, ok := new(big.Rat).SetString(text)
		if !hash || !ok {
			return maybe
		}
		if n.Cmp(have) == 0 {
			found = yes
		}
	}
	return found
}

// ask counts what one answer costs.
func (m *made) ask(sql string, args ...any) (pgx.Rows, error) {
	if m.facts.steps++; m.facts.steps > maxSteps {
		return nil, &Problem{422, "too-costly", "the code is made of several codes, and too much would have to be compared", ""}
	}
	return m.t.query(strings.ReplaceAll(sql, "LOAD", fmt.Sprint(m.v.LoadID)), args...)
}

func (m *made) above(c int32) (map[int32]bool, error) {
	if have, ok := m.facts.above[c]; ok {
		return have, nil
	}
	rows, err := m.ask("SELECT ancestor FROM above_lLOAD WHERE concept = $1", c)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	all := map[int32]bool{c: true}
	for _, a := range list {
		all[a] = true
	}
	m.facts.above[c] = all
	return all, err
}

func (m *made) under(high, low int32) (bool, error) {
	all, err := m.above(low)
	return all[high], err
}

// groupsOf returns what the files say about a concept, in groups. They repeat what it has from those
// above it. What is in no group is alone.
func (m *made) groupsOf(c int32) ([][]fact, error) {
	if have, ok := m.facts.groups[c]; ok {
		return have, nil
	}
	rows, err := m.ask(`SELECT r.type, coalesce(t.code, ''), coalesce(r.value, ''), r.grp FROM relation_lLOAD r LEFT JOIN concept_lLOAD t ON t.id = r.target WHERE r.source = $1 ORDER BY r.grp`, c)
	if err != nil {
		return nil, err
	}
	var all [][]fact
	var one fact
	var target string
	var group, last int32
	_, err = pgx.ForEachRow(rows, []any{&one.name, &target, &one.literal, &group}, func() error {
		f := fact{name: one.name, literal: one.literal}
		if target != "" {
			f.value = &expression.Expression{Focus: []string{target}}
		}
		if group == 0 || group != last {
			all = append(all, nil)
		}
		last = group
		all[len(all)-1] = append(all[len(all)-1], f)
		return nil
	})
	m.facts.groups[c] = all
	return all, err
}

// know finds the concept of a code that came with a group of a concept.
func (m *made) know(code string) (int32, error) {
	if c := m.parts[code]; c != nil {
		return c.ID, nil
	}
	c, err := m.t.find(m.v, "code = $3", code)
	if err == nil && c == nil {
		err = errors.New("a relationship leads to nothing")
	}
	if err != nil {
		return 0, err
	}
	m.parts[code] = c
	return c.ID, nil
}

// all returns all groups that are true for an expression.
func (m *made) all(e *expression.Expression) ([][]fact, error) {
	all, err := m.own(e)
	if err != nil {
		return nil, err
	}
	for _, f := range e.Focus {
		id, err := m.know(f)
		if err != nil {
			return nil, err
		}
		more, err := m.groupsOf(id)
		if err != nil {
			return nil, err
		}
		all = append(all, more...)
	}
	return all, nil
}

func (m *made) own(e *expression.Expression) ([][]fact, error) {
	var all [][]fact
	for _, g := range e.Groups {
		var one []fact
		for _, a := range g.Attributes {
			id, err := m.know(a.Name)
			if err != nil {
				return nil, err
			}
			one = append(one, fact{id, a.Value, a.Literal})
		}
		all = append(all, one)
	}
	return all, nil
}

// covers reports whether it can be shown that everything that low means is also high.
func (m *made) covers(high, low *expression.Expression) (bool, error) {
	if high.Subtype { // it is only something under what it says, and nobody knows what
		return high == low, nil
	}
	for _, f := range high.Focus {
		id, err := m.know(f)
		if err != nil {
			return false, err
		}
		if ok, err := m.focus(id, low); err != nil || !ok {
			return false, err
		}
	}
	own, err := m.own(high)
	if err != nil {
		return false, err
	}
	return m.have(own, low)
}

// have reports whether low has all these groups.
func (m *made) have(groups [][]fact, low *expression.Expression) (bool, error) {
	if len(groups) == 0 {
		return true, nil
	}
	lows, err := m.all(low)
	if err != nil {
		return false, err
	}
	for _, g := range groups {
		found := false
		for _, l := range lows {
			if found, err = m.fits(g, l); err != nil {
				return false, err
			}
			if found {
				break
			}
		}
		if !found {
			return false, nil
		}
	}
	return true, nil
}

func (m *made) fits(high, low []fact) (bool, error) {
	for _, h := range high {
		found := false
		for _, l := range low {
			ok, err := m.under(h.name, l.name)
			if err != nil {
				return false, err
			}
			switch {
			case !ok:
			case h.value != nil && l.value != nil:
				if found, err = m.covers(h.value, l.value); err != nil {
					return false, err
				}
			case h.value == nil && l.value == nil:
				found = sameLiteral(h.literal, l.literal)
			}
			if found {
				break
			}
		}
		if !found {
			return false, nil
		}
	}
	return true, nil
}

func sameLiteral(a, b string) bool {
	if a == b {
		return true
	}
	if !strings.HasPrefix(a, "#") || !strings.HasPrefix(b, "#") {
		return false
	}
	x, ok := new(big.Rat).SetString(a[1:])
	y, also := new(big.Rat).SetString(b[1:])
	return ok && also && x.Cmp(y) == 0
}

// focus reports whether low is under the concept high: because one of its own is, or because low has
// everything that defines high.
func (m *made) focus(high int32, low *expression.Expression) (bool, error) {
	for _, f := range low.Focus {
		id, err := m.know(f)
		if err != nil {
			return false, err
		}
		if ok, err := m.under(high, id); err != nil || ok {
			return ok, err
		}
	}
	key := [2]any{high, low.String()}
	if answer, ok := m.facts.proving[key]; ok {
		return answer, nil
	}
	m.facts.proving[key] = false // while it is being worked out, and a circle proves nothing
	parents, groups, err := m.definition(high)
	if err != nil || parents == nil {
		return false, err
	}
	for _, p := range parents {
		if ok, err := m.focus(p, low); err != nil || !ok {
			return false, err
		}
	}
	ok, err := m.have(groups, low)
	m.facts.proving[key] = ok
	return ok, err
}

// definition returns what is enough to be a concept, or nil if the files don't say all of it.
func (m *made) definition(c int32) ([]int32, [][]fact, error) {
	defined, ok := m.facts.defined[c]
	if !ok {
		rows, err := m.ask("SELECT p.parent FROM parent_lLOAD p WHERE p.child = $1 AND EXISTS (SELECT FROM property_lLOAD x WHERE x.concept = $1 AND x.code = 'sufficientlyDefined' AND x.value = 'true') ORDER BY p.parent", c)
		if err != nil {
			return nil, nil, err
		}
		if m.facts.parents[c], err = pgx.CollectRows(rows, pgx.RowTo[int32]); err != nil {
			return nil, nil, err
		}
		defined = len(m.facts.parents[c]) > 0
		m.facts.defined[c] = defined
	}
	if !defined {
		return nil, nil, nil
	}
	parents := m.facts.parents[c]
	groups, err := m.groupsOf(c)
	if err != nil || len(parents) > 1 {
		return parents, groups, err
	}
	// If all of it is also true for the only one above, something that matters is not in the files.
	up, err := m.groupsOf(parents[0])
	if err != nil {
		return nil, nil, err
	}
	for _, g := range groups {
		more := true
		for _, u := range up {
			ok, err := m.fits(g, u)
			if err != nil {
				return nil, nil, err
			}
			more = more && !ok
		}
		if more {
			return parents, groups, nil
		}
	}
	return nil, nil, nil
}

// compare says how two codes relate, of which at least one is made of several.
func (t *Tx) compare(v Version, a, b *Concept) (string, error) {
	if v.Hierarchy != "is-a" {
		return "", unsupported("the files of this code system don't say which code is under which")
	}
	m := a.made
	if m == nil {
		m = b.made
	}
	expressions := [2]*expression.Expression{}
	for i, c := range []*Concept{a, b} {
		if c.made != nil {
			expressions[i] = c.made.Expression
			for code, part := range c.made.parts {
				m.parts[code] = part
			}
			continue
		}
		expressions[i] = &expression.Expression{Focus: []string{c.Code}}
		m.parts[c.Code] = c
	}
	down, err := m.covers(expressions[0], expressions[1])
	if err != nil {
		return "", err
	}
	up, err := m.covers(expressions[1], expressions[0])
	switch {
	case err != nil:
		return "", err
	case up && down, a.Code == b.Code:
		return "equivalent", nil
	case down:
		return "subsumes", nil
	case up:
		return "subsumed-by", nil
	}
	return "", notKnown("one of the codes is made of several codes, and what is loaded does not show how they relate")
}
