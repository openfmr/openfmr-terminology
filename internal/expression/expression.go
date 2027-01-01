// Package expression reads codes that are made of several codes, in the compositional grammar of SNOMED CT.
package expression

import (
	"errors"
	"slices"
	"strings"
)

// Expression is made of one or more concepts and what is special about them.
type Expression struct {
	// Subtype says that it is only something under this, and not all of it. It starts with <<<.
	Subtype bool
	Focus   []string
	Groups  []Group
}

// Group are attributes that belong together. Without brackets, each attribute is alone, and Open is true.
type Group struct {
	Open       bool
	Attributes []Attribute
}

// Attribute has a Value, or a Literal as in the files of SNOMED CT: #5, "text", true or false.
type Attribute struct {
	Name    string
	Value   *Expression
	Literal string
}

// Plain returns the code if the expression is just one.
func (e *Expression) Plain() string {
	if len(e.Focus) == 1 && len(e.Groups) == 0 && !e.Subtype {
		return e.Focus[0]
	}
	return ""
}

// String writes the expression without names, and always in the same order.
func (e *Expression) String() string {
	return e.write(func(code string) string { return code }, true)
}

// Named writes the expression in its own order, with a name after each code.
func (e *Expression) Named(name func(code string) string) string {
	return e.write(func(code string) string {
		if n := name(code); n != "" {
			return code + "|" + n + "|"
		}
		return code
	}, false)
}

func (e *Expression) write(code func(string) string, sorted bool) string {
	list := func(all []string, between string) string {
		if sorted {
			slices.Sort(all)
		}
		return strings.Join(all, between)
	}
	var focus, open, groups []string
	for _, f := range e.Focus {
		focus = append(focus, code(f))
	}
	for _, g := range e.Groups {
		var attributes []string
		for _, a := range g.Attributes {
			value := a.Literal
			if a.Value != nil {
				if value = a.Value.write(code, sorted); a.Value.Plain() == "" {
					value = "(" + value + ")"
				}
			}
			attributes = append(attributes, code(a.Name)+"="+value)
		}
		if g.Open {
			open = append(open, attributes...)
		} else {
			groups = append(groups, "{"+list(attributes, ",")+"}")
		}
	}
	s := list(focus, "+")
	if e.Subtype {
		s = "<<<" + s
	}
	if len(open)+len(groups) == 0 {
		return s
	}
	parts := groups
	if len(open) > 0 {
		one := list(open, ",")
		list(groups, "")
		parts = append([]string{one}, groups...)
	} else {
		list(parts, "")
	}
	return s + ":" + strings.Join(parts, ",")
}

// Codes returns all codes, each one once.
func (e *Expression) Codes() []string {
	all := map[string]bool{}
	e.codes(all)
	var list []string
	for c := range all {
		list = append(list, c)
	}
	slices.Sort(list)
	return list
}

func (e *Expression) codes(all map[string]bool) {
	for _, f := range e.Focus {
		all[f] = true
	}
	for _, g := range e.Groups {
		for _, a := range g.Attributes {
			all[a.Name] = true
			if a.Value != nil {
				a.Value.codes(all)
			}
		}
	}
}

// ErrInvalid says that a text is not an expression. It does not say where, because the text is a code.
var ErrInvalid = errors.New("this is not an expression in the grammar of SNOMED CT")

// ErrDeep says that an expression may be right, but is nested too deeply to work with.
var ErrDeep = errors.New("the expression is nested too deeply")

const maxDepth = 10

type parser struct {
	s     string
	at    int
	depth int
}

// Parse reads an expression.
func Parse(s string) (e *Expression, err error) {
	p := &parser{s: s}
	defer func() {
		switch x := recover(); x {
		case nil:
		case ErrInvalid, ErrDeep:
			e, err = nil, x.(error)
		default:
			panic(x)
		}
	}()
	subtype := p.take("<<<")
	if !subtype {
		p.take("===")
	}
	e = p.expression()
	e.Subtype = subtype
	if p.space(); p.at < len(s) {
		panic(ErrInvalid)
	}
	return e, nil
}

func (p *parser) space() {
	for p.at < len(p.s) && strings.IndexByte(" \t\r\n", p.s[p.at]) >= 0 {
		p.at++
	}
}

// take reports whether x comes next, after spaces, and goes past it.
func (p *parser) take(x string) bool {
	p.space()
	if !strings.HasPrefix(p.s[p.at:], x) {
		return false
	}
	p.at += len(x)
	return true
}

func (p *parser) need(x string) {
	if !p.take(x) {
		panic(ErrInvalid)
	}
}

func (p *parser) next() byte {
	if p.space(); p.at < len(p.s) {
		return p.s[p.at]
	}
	return 0
}

func (p *parser) digits() string {
	from := p.at
	for p.at < len(p.s) && p.s[p.at] >= '0' && p.s[p.at] <= '9' {
		p.at++
	}
	return p.s[from:p.at]
}

// concept reads a code and the name that can be after it. Names are not checked: they help people to read.
func (p *parser) concept() string {
	p.space()
	id := p.digits()
	if len(id) < 6 || len(id) > 18 || id[0] == '0' {
		panic(ErrInvalid)
	}
	if p.take("|") {
		end := strings.IndexByte(p.s[p.at:], '|')
		if end < 0 || strings.TrimSpace(p.s[p.at:p.at+end]) == "" {
			panic(ErrInvalid)
		}
		p.at += end + 1
	}
	return id
}

func (p *parser) expression() *Expression {
	if p.depth++; p.depth > maxDepth {
		panic(ErrDeep)
	}
	defer func() { p.depth-- }()
	e := &Expression{Focus: []string{p.concept()}}
	for p.take("+") {
		e.Focus = append(e.Focus, p.concept())
	}
	if !p.take(":") {
		return e
	}
	// Attributes without a group can only come first. A comma before a group may be left out.
	if p.next() != '{' {
		for {
			e.Groups = append(e.Groups, Group{true, []Attribute{p.attribute()}})
			comma := p.take(",")
			if p.next() == '{' {
				break
			}
			if !comma {
				return e
			}
		}
	}
	for {
		p.need("{")
		g := Group{Attributes: []Attribute{p.attribute()}}
		for p.take(",") {
			g.Attributes = append(g.Attributes, p.attribute())
		}
		p.need("}")
		e.Groups = append(e.Groups, g)
		if !p.take(",") && p.next() != '{' {
			return e
		}
	}
}

func (p *parser) attribute() Attribute {
	a := Attribute{Name: p.concept()}
	p.need("=")
	switch c := p.next(); {
	case c == '(':
		p.at++
		a.Value = p.expression()
		p.need(")")
	case c == '#':
		p.at++
		a.Literal = "#" + p.number()
	case c == '"':
		from := p.at
		for p.at++; p.at < len(p.s) && p.s[p.at] != '"'; p.at++ {
			if p.s[p.at] == '\\' {
				if p.at++; p.at >= len(p.s) || p.s[p.at] != '"' && p.s[p.at] != '\\' {
					panic(ErrInvalid)
				}
			}
		}
		if p.at >= len(p.s) || p.at == from+1 {
			panic(ErrInvalid)
		}
		p.at++
		a.Literal = p.s[from:p.at]
	case c >= '0' && c <= '9':
		a.Value = &Expression{Focus: []string{p.concept()}}
	default:
		for _, word := range []string{"true", "false"} {
			if len(p.s)-p.at >= len(word) && strings.EqualFold(p.s[p.at:p.at+len(word)], word) {
				p.at += len(word)
				a.Literal = word
				return a
			}
		}
		panic(ErrInvalid)
	}
	return a
}

func (p *parser) number() string {
	from := p.at
	if p.at < len(p.s) && (p.s[p.at] == '-' || p.s[p.at] == '+') {
		p.at++
	}
	whole := p.digits()
	if whole == "" || len(whole) > 1 && whole[0] == '0' {
		panic(ErrInvalid)
	}
	if p.at < len(p.s) && p.s[p.at] == '.' {
		if p.at++; p.digits() == "" {
			panic(ErrInvalid)
		}
	}
	return strings.TrimPrefix(p.s[from:p.at], "+")
}
