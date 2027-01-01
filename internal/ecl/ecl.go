// Package ecl reads the Expression Constraint Language of SNOMED CT. It understands nearly all
// of version 2.2, and names what it does not support instead of guessing.
package ecl

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Expr is a set of concepts.
type Expr interface{ expr() }

// Concept is one concept, and Any is all of them.
type (
	Concept struct{ ID string }
	Any     struct{}
)

// Walk goes up or down from a set: < << <! <<! > >> >! or >>!.
type Walk struct {
	Op string
	Of Expr
}

// Members are the members of the reference sets in Of.
type Members struct{ Of Expr }

// Compound joins sets with AND, OR or MINUS. MINUS has two parts.
type Compound struct {
	Op    string
	Parts []Expr
}

// Refined are the concepts in Of that have the relationships in By.
type Refined struct {
	Of Expr
	By Refinement
}

// Edge are the concepts of a set with no other one of it above them, !!>, or below them, !!<.
type Edge struct {
	Op string
	Of Expr
}

// Dotted are the values that the concepts in Of have for the attributes in Name.
type Dotted struct{ Of, Name Expr }

// Filtered are the concepts in Of for which all filters are true. With Names, the filters are about a
// name, and one name of the concept must fit them all.
type Filtered struct {
	Of    Expr
	Names bool
	By    []Filter
}

// History adds the old concepts of which something in Of took the place, by the reference sets in Sets,
// or if it is nil, by those of the profile: MIN, MOD or MAX.
type History struct {
	Of      Expr
	Profile string
	Sets    Expr
}

func (Concept) expr()  {}
func (Any) expr()      {}
func (Walk) expr()     {}
func (Members) expr()  {}
func (Compound) expr() {}
func (Refined) expr()  {}
func (Edge) expr()     {}
func (Dotted) expr()   {}
func (Filtered) expr() {}
func (History) expr()  {}

// Filter is a condition on a concept or a name. Field says which of the others is used:
//
//	active                         Words, true or false
//	definitionStatus, type         Words, such as primitive or syn
//	language                       Words
//	moduleId, typeId               Of
//	effectiveTime                  Words, with 8 digits each
//	term                           Terms
//	dialectId                      Dialects
type Filter struct {
	Field, Op string // Op is = or !=, and for effectiveTime also < <= > >=
	Words     []string
	Of        Expr
	Terms     []Term
	Dialects  []Dialect
}

// Term is a text to look for: the starts of words, or with Wild, the whole text, in which * stands for
// anything. Exact is the text itself, as in values of attributes.
type Term struct {
	Kind string // match, wild or exact
	Text string // in wild, \ is before a \ or * that stands for itself
}

// Dialect is a language reference set, and how a name must be in it: preferred, acceptable, or "" for both.
type Dialect struct{ ID, Use string }

// Refinement is a condition on the relationships of a concept.
type Refinement interface{ refinement() }

// Attribute asks for a relationship with a type in Name and a value in Value, or with Not, outside of it.
type Attribute struct {
	Name, Value Expr
	Not         bool
}

// Group asks for one relationship group in which the condition is true.
type Group struct{ Of Refinement }

// Several joins conditions with AND or OR.
type Several struct {
	Op    string
	Parts []Refinement
}

// Compare asks for a relationship with a number, text, or true or false.
type Compare struct {
	Name   Expr
	Op     string // = != < <= > >=
	Number string // a decimal number, or ""
	Bool   string // true, false or ""
	Texts  []Term
}

// Back asks for a relationship from a concept in Value to this one.
type Back struct {
	Name, Value Expr
	Not         bool
}

// Count says how often something must be true: an Attribute, Compare, Back or Group. Max is -1 for any
// number.
type Count struct {
	Of       Refinement
	Min, Max int
}

func (Compare) refinement()   {}
func (Back) refinement()      {}
func (Count) refinement()     {}
func (Attribute) refinement() {}
func (Group) refinement()     {}
func (Several) refinement()   {}

// Error says what is wrong with an expression. It does not repeat it.
type Error struct {
	Unsupported bool // it can be right, but this package does not support it
	Text        string
}

func (e *Error) Error() string { return e.Text }

const (
	maxLength = 20_000
	maxDepth  = 40
	maxParts  = 500
)

type token struct {
	kind  string // the symbol itself, or id, word, text, or end
	value string
	at    int // which character, from 1
	match int // of ( the place of its )
}

type parser struct {
	tokens       []token
	next         int
	depth, parts int
}

// Parse reads an expression.
func Parse(s string) (e Expr, err error) {
	if len(s) > maxLength || !utf8.ValidString(s) {
		return nil, &Error{Text: "the ECL expression is too long or not valid"}
	}
	defer func() {
		if r := recover(); r != nil {
			problem, ok := r.(*Error)
			if !ok {
				panic(r)
			}
			e, err = nil, problem
		}
	}()
	p := &parser{}
	p.read(s)
	e = p.expression()
	if p.peek().kind != "end" {
		p.wrong()
	}
	return e, nil
}

func unsupported(what string) {
	panic(&Error{Unsupported: true, Text: "the ECL expression has " + what + ", which this server does not support"})
}

func (p *parser) peek() token { return p.tokens[p.next] }

func (p *parser) take() token {
	t := p.tokens[p.next]
	if t.kind != "end" {
		p.next++
	}
	return t
}

func (p *parser) wrong() {
	t := p.peek()
	switch t.kind {
	case "^R":
		unsupported("a search for reference sets that contain a concept")
	case "word":
		switch w := strings.ToLower(t.value); w {
		case "and", "or", "minus":
			panic(&Error{Text: fmt.Sprintf("the ECL expression is not clear at character %d: AND, OR and MINUS need brackets when they are used together", t.at)})
		}
	}
	panic(&Error{Text: fmt.Sprintf("the ECL expression is not valid at character %d", t.at)})
}

// read splits the text into tokens.
func (p *parser) read(s string) {
	bad := func(i int) {
		panic(&Error{Text: fmt.Sprintf("the ECL expression is not valid at character %d", utf8.RuneCountInString(s[:i])+1)})
	}
	letter := func(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	symbols := []string{"!!>", "!!<", "<<!", ">>!", "<<", ">>", "<!", ">!", "<=", ">=", "<>", "!=", "{{", "}}", "..", "<", ">", "=", "^", "*", ":", ",", "(", ")", "{", "}", "[", "]", ".", "+"}
	filters := 0 // how many {{ are open
	var brackets []int
	for i := 0; i < len(s); {
		start, t := i, token{at: utf8.RuneCountInString(s[:i]) + 1}
		switch c := s[i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
			continue
		case strings.HasPrefix(s[i:], "/*"):
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				bad(i)
			}
			i += end + 4
			continue
		case c == '|': // a term is only for people, and only after a concept
			end := strings.IndexByte(s[i+1:], '|')
			if end < 0 || strings.TrimSpace(s[i+1:i+1+end]) == "" || len(p.tokens) == 0 || p.tokens[len(p.tokens)-1].kind != "id" || p.tokens[len(p.tokens)-1].match != 0 {
				bad(i)
			}
			p.tokens[len(p.tokens)-1].match = -1 // it has its term
			i += end + 2
			continue
		case c == '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
			if i >= len(s) {
				bad(start)
			}
			t.kind, t.value = "text", s[start+1:i]
			i++
		case c == '#':
			if i++; i < len(s) && (s[i] == '-' || s[i] == '+') {
				i++
			}
			from := i
			for i < len(s) && digit(s[i]) {
				i++
			}
			if i == from {
				bad(start)
			}
			if i+1 < len(s) && s[i] == '.' && digit(s[i+1]) {
				for i++; i < len(s) && digit(s[i]); i++ {
				}
			}
			t.kind, t.value = "value", strings.TrimPrefix(s[start+1:i], "+")
		case digit(c):
			for i < len(s) && digit(s[i]) {
				i++
			}
			t.kind, t.value = "id", s[start:i]
			if len(t.value) < 6 || len(t.value) > 18 || c == '0' {
				t.kind = "number"
			}
		case letter(c):
			for i < len(s) && (letter(s[i]) || digit(s[i]) || s[i] == '-') {
				i++
			}
			t.kind, t.value = "word", s[start:i]
			if symbol := long[strings.ToLower(t.value)]; symbol != "" {
				t.kind = symbol
			}
		default:
			for _, x := range symbols {
				if strings.HasPrefix(s[i:], x) && (x != "}}" || filters > 0) {
					t.kind = x
					break
				}
			}
			if t.kind == "" {
				bad(i)
			}
			switch t.kind {
			case "{{":
				filters++
			case "}}":
				filters--
			}
			i += len(t.kind)
			if t.kind == "^" && i < len(s) && s[i]|0x20 == 'r' && (i+1 == len(s) || !letter(s[i+1])) {
				t.kind = "^R"
				i++
			}
		}
		switch t.kind {
		case "(":
			brackets = append(brackets, len(p.tokens))
		case ")":
			if len(brackets) == 0 {
				bad(start)
			}
			p.tokens[brackets[len(brackets)-1]].match = len(p.tokens)
			brackets = brackets[:len(brackets)-1]
		}
		if n := len(p.tokens); t.kind == "=" && n > 0 && p.tokens[n-1].kind == "word" && strings.EqualFold(p.tokens[n-1].value, "not") {
			p.tokens[n-1].kind = "!=" // the long form is NOT =
			continue
		}
		p.tokens = append(p.tokens, t)
	}
	if len(brackets) > 0 {
		bad(len(s))
	}
	p.tokens = append(p.tokens, token{kind: "end", at: utf8.RuneCountInString(s) + 1})
}

// long are the words that can stand for a symbol.
var long = map[string]string{
	"descendantof": "<", "descendantorselfof": "<<", "childof": "<!", "childorselfof": "<<!",
	"ancestorof": ">", "ancestororselfof": ">>", "parentof": ">!", "parentorselfof": ">>!",
	"memberof": "^", "any": "*", "top": "!!>", "bottom": "!!<",
}

func (p *parser) enter() {
	p.parts++
	if p.depth++; p.depth > maxDepth || p.parts > maxParts {
		panic(&Error{Unsupported: true, Text: "the ECL expression is too large or nested too deeply"})
	}
}

// joint reads a word or comma between two parts, or returns "".
func (p *parser) joint(minus bool) string {
	switch t := p.peek(); {
	case t.kind == ",":
		p.take()
		return "AND"
	case t.kind == "word":
		w := strings.ToUpper(t.value)
		if w == "AND" || w == "OR" || w == "MINUS" && minus {
			p.take()
			return w
		}
	}
	return ""
}

func (p *parser) expression() Expr {
	p.enter()
	defer func() { p.depth-- }()
	first := p.sub()
	if p.peek().kind == ":" {
		p.take()
		return Refined{first, p.refinement(false)}
	}
	if p.peek().kind == "." {
		for p.peek().kind == "." {
			p.take()
			first = Dotted{first, p.sub()}
		}
		return first
	}
	op := p.joint(true)
	if op == "" {
		return first
	}
	c := Compound{op, []Expr{first, p.sub()}}
	for op != "MINUS" {
		here := p.next
		more := p.joint(true)
		if more == "" {
			break
		}
		if more != op {
			p.next = here
			p.wrong()
		}
		c.Parts = append(c.Parts, p.sub())
	}
	return c
}

func (p *parser) sub() Expr {
	e := p.set()
	for p.peek().kind == "{{" {
		p.parts++
		p.take()
		if p.peek().kind == "+" {
			e = p.history(e)
			p.need("}}")
			break // it comes last
		}
		e = p.filters(e)
		p.need("}}")
	}
	return e
}

func (p *parser) need(kind string) {
	if p.peek().kind != kind {
		p.wrong()
	}
	p.take()
}

func (p *parser) set() Expr {
	p.enter()
	defer func() { p.depth-- }()
	t := p.peek()
	if t.kind == "!!>" || t.kind == "!!<" {
		p.take()
		if !slices.Contains([]string{"^", "^R", "(", "id", "*"}, p.peek().kind) {
			p.wrong()
		}
		return Edge{t.kind, p.set()}
	}
	if slices.Contains([]string{"<", "<<", "<!", "<<!", ">", ">>", ">!", ">>!"}, t.kind) {
		p.take()
		if k := p.peek().kind; !slices.Contains([]string{"^", "^R", "(", "id", "*", "["}, k) {
			p.wrong() // two operators need brackets
		}
		return Walk{t.kind, p.set()}
	}
	if t.kind == "^" {
		p.take()
		if p.peek().kind == "[" {
			unsupported("a choice of reference set fields")
		}
		return Members{p.focus()}
	}
	return p.focus()
}

func (p *parser) focus() Expr {
	switch t := p.peek(); t.kind {
	case "id":
		p.take()
		return Concept{t.value}
	case "*":
		p.take()
		return Any{}
	case "(":
		p.take()
		e := p.expression()
		if p.peek().kind != ")" {
			p.wrong()
		}
		p.take()
		return e
	}
	p.wrong()
	return nil
}

func (p *parser) refinement(inGroup bool) Refinement {
	p.enter()
	defer func() { p.depth-- }()
	first := p.condition(inGroup)
	op := p.joint(false)
	if op == "" {
		return first
	}
	s := Several{op, []Refinement{first, p.condition(inGroup)}}
	for {
		here := p.next
		more := p.joint(false)
		if more == "" {
			return s
		}
		if more != op {
			p.next = here
			p.wrong()
		}
		s.Parts = append(s.Parts, p.condition(inGroup))
	}
}

func (p *parser) condition(inGroup bool) Refinement {
	p.parts++
	if p.peek().kind == "[" {
		c := p.cardinality()
		c.Of = p.condition(inGroup)
		switch c.Of.(type) {
		case Several, Count:
			p.wrong() // it is only for one attribute or group
		}
		return c
	}
	t := p.peek()
	switch {
	case t.kind == "{" && !inGroup:
		p.take()
		r := p.refinement(true)
		if p.peek().kind != "}" {
			p.wrong()
		}
		p.take()
		return Group{r}
	case t.kind == "(" && !slices.Contains([]string{"=", "!=", "<>", "<", "<=", ">", ">="}, p.tokens[t.match+1].kind):
		p.take()
		r := p.refinement(inGroup)
		if p.peek().kind != ")" {
			p.wrong()
		}
		p.take()
		return r
	}
	if t.kind == "word" && (strings.EqualFold(t.value, "R") || strings.EqualFold(t.value, "reverseOf")) {
		p.take()
		if inGroup {
			unsupported("a reverse attribute in a group")
		}
		b := Back{Name: p.sub(), Not: p.comparison(false) == "!="}
		b.Value = p.sub()
		return b
	}
	name := p.sub()
	op := p.comparison(true)
	c := Compare{Name: name, Op: op}
	switch v := p.peek(); {
	case v.kind == "value":
		p.take()
		c.Number = v.value
		return c
	case op != "=" && op != "!=":
		p.wrong()
	case v.kind == "word" && (strings.EqualFold(v.value, "true") || strings.EqualFold(v.value, "false")):
		p.take()
		c.Bool = strings.ToLower(v.value)
		return c
	case p.term(p.next) || v.kind == "(" && p.term(p.next+1):
		c.Texts = p.terms("exact")
		for _, t := range c.Texts {
			if t.Kind == "match" {
				unsupported("match: for the text of an attribute")
			}
		}
		return c
	}
	return Attribute{name, p.sub(), op == "!="}
}

// comparison reads = or !=, and with order also < and the like.
func (p *parser) comparison(order bool) string {
	switch t := p.peek(); t.kind {
	case "=", "!=":
		p.take()
		return t.kind
	case "<>":
		p.take()
		return "!="
	case "<", "<=", ">", ">=":
		if order {
			p.take()
			return t.kind
		}
	}
	p.wrong()
	return ""
}

// cardinality reads how often something must be true, as in [0..1], [1..*] or [0 to many].
func (p *parser) cardinality() Count {
	p.take()
	number := func() int {
		t := p.peek()
		if t.kind != "number" && t.kind != "id" {
			p.wrong()
		}
		n, err := strconv.ParseUint(t.value, 10, 16)
		if err != nil {
			p.wrong()
		}
		p.take()
		return int(n)
	}
	c := Count{Min: number(), Max: -1}
	if t := p.peek(); t.kind != ".." && (t.kind != "word" || !strings.EqualFold(t.value, "to")) {
		p.wrong()
	}
	p.take()
	if t := p.peek(); t.kind == "*" || t.kind == "word" && strings.EqualFold(t.value, "many") {
		p.take()
	} else if c.Max = number(); c.Max < c.Min {
		p.wrong()
	}
	p.need("]")
	return c
}

// term reports whether a text to look for starts at a token.
func (p *parser) term(at int) bool {
	t := p.tokens[at]
	return t.kind == "text" || t.kind == "word" && (strings.EqualFold(t.value, "match") || strings.EqualFold(t.value, "wild"))
}

// terms reads a text, or several in brackets. kind is for those that don't say theirs.
func (p *parser) terms(kind string) []Term {
	one := func() Term {
		t := Term{Kind: kind}
		if w := p.peek(); w.kind == "word" && p.term(p.next) {
			t.Kind = strings.ToLower(w.value)
			p.take()
			p.need(":")
		}
		x := p.peek()
		if x.kind != "text" || x.value == "" {
			p.wrong()
		}
		p.take()
		t.Text = x.value
		if t.Kind != "wild" {
			t.Text = strings.NewReplacer(`\\`, `\`, `\"`, `"`).Replace(t.Text)
		}
		return t
	}
	if p.peek().kind != "(" {
		return []Term{one()}
	}
	p.take()
	var list []Term
	for p.peek().kind != ")" || len(list) == 0 {
		p.parts++
		list = append(list, one())
	}
	p.take()
	return list
}

func (p *parser) history(of Expr) Expr {
	p.take()
	t := p.peek()
	h := History{Of: of}
	switch strings.ToUpper(t.value) {
	case "HISTORY", "HISTORY-MAX":
		h.Profile = "MAX"
	case "HISTORY-MIN":
		h.Profile = "MIN"
	case "HISTORY-MOD":
		h.Profile = "MOD"
	default:
		p.wrong()
	}
	p.take()
	if strings.EqualFold(t.value, "HISTORY") && p.peek().kind == "(" {
		h.Profile, h.Sets = "", p.focus()
	}
	return h
}

// filters reads what is between {{ and }}.
func (p *parser) filters(of Expr) Expr {
	f := Filtered{Of: of, Names: true}
	if t := p.peek(); t.kind == "word" && p.tokens[p.next+1].kind == "word" {
		switch strings.ToUpper(t.value) {
		case "C":
			f.Names = false
		case "D":
		case "M":
			unsupported("a filter on the members of a reference set")
		default:
			p.wrong()
		}
		p.take()
	}
	for {
		p.parts++
		f.By = append(f.By, p.filter(f.Names))
		if p.peek().kind != "," {
			return f
		}
		p.take()
	}
}

func (p *parser) filter(names bool) Filter {
	t := p.peek()
	if t.kind != "word" {
		p.wrong()
	}
	f := Filter{}
	for _, x := range map[bool][]string{false: {"active", "definitionStatus", "definitionStatusId", "moduleId", "effectiveTime"},
		true: {"term", "language", "type", "typeId", "dialectId", "active", "dialect", "moduleId", "effectiveTime", "id"}}[names] {
		if strings.EqualFold(x, t.value) {
			f.Field = x
		}
	}
	if f.Field == "" {
		p.wrong()
	}
	p.take()
	f.Op = p.comparison(!names && f.Field == "effectiveTime")
	word := func(allowed ...string) {
		for _, w := range p.several("word") {
			w = strings.ToLower(w)
			if len(allowed) > 0 && !slices.Contains(allowed, w) {
				p.next--
				p.wrong()
			}
			f.Words = append(f.Words, w)
		}
	}
	switch f.Field {
	case "active":
		v := p.take()
		switch strings.ToLower(v.value) {
		case "true", "1":
			f.Words = []string{"true"}
		case "false", "0":
			f.Words = []string{"false"}
		default:
			p.next--
			p.wrong()
		}
		if names && (f.Op == "=") != (f.Words[0] == "true") {
			unsupported("a filter for names that are no longer active")
		}
	case "definitionStatus":
		word("primitive", "defined")
	case "definitionStatusId":
		f.Field = "definitionStatus"
		for _, id := range p.several("id") {
			name := map[string]string{"900000000000074008": "primitive", "900000000000073002": "defined"}[id]
			if name == "" {
				unsupported("another definition status than primitive and defined")
			}
			f.Words = append(f.Words, name)
		}
	case "language":
		word()
	case "type":
		word("syn", "fsn", "def")
	case "term":
		f.Terms = p.terms("match")
	case "dialectId":
		f.Dialects = p.dialects()
	case "moduleId", "typeId":
		if names && f.Field == "moduleId" {
			unsupported("a filter on the module of a name")
		}
		if p.peek().kind == "(" && p.tokens[p.next+1].kind == "id" && p.tokens[p.next+2].kind == "id" {
			c := Compound{Op: "OR"}
			for _, id := range p.several("id") {
				c.Parts = append(c.Parts, Concept{id})
			}
			f.Of = c
		} else {
			f.Of = p.sub()
		}
	case "effectiveTime":
		if names {
			unsupported("a filter on the date of a name")
		}
		f.Words = p.several("text")
		for _, w := range f.Words {
			if len(w) != 8 || strings.Trim(w, "0123456789") != "" {
				p.next--
				p.wrong()
			}
		}
	case "dialect":
		unsupported("a dialect by its name; use dialectId and the number of the language reference set")
	case "id":
		unsupported("a filter on the number of a name")
	}
	return f
}

// several reads one value, or some in brackets.
func (p *parser) several(kind string) []string {
	one := func() string {
		if p.peek().kind != kind {
			p.wrong()
		}
		return p.take().value
	}
	if p.peek().kind != "(" {
		return []string{one()}
	}
	p.take()
	var list []string
	for p.peek().kind != ")" || len(list) == 0 {
		p.parts++
		list = append(list, one())
	}
	p.take()
	return list
}

// dialects reads language reference sets. Each can have (prefer) or (accept) after it, and one after the
// brackets is for all that have none.
func (p *parser) dialects() []Dialect {
	use := func() (string, bool) {
		if p.peek().kind != "(" {
			return "", false
		}
		p.take()
		var uses []string
		for p.peek().kind != ")" || len(uses) == 0 {
			switch t := p.peek(); strings.ToLower(t.value) {
			case "prefer", "preferred", "900000000000548007":
				uses = append(uses, "preferred")
			case "accept", "acceptable", "900000000000549004":
				uses = append(uses, "acceptable")
			default:
				p.wrong()
			}
			p.take()
		}
		p.take()
		if slices.Contains(uses, "preferred") && slices.Contains(uses, "acceptable") {
			return "", true
		}
		return uses[0], true
	}
	one := func() (Dialect, bool) {
		if p.peek().kind != "id" {
			unsupported("a language reference set that is not named by its number")
		}
		d := Dialect{ID: p.take().value}
		has := false
		d.Use, has = use()
		return d, has
	}
	if p.peek().kind != "(" {
		d, _ := one()
		return []Dialect{d}
	}
	p.take()
	var list []Dialect
	var open []int
	for p.peek().kind != ")" || len(list) == 0 {
		p.parts++
		d, has := one()
		if !has {
			open = append(open, len(list))
		}
		list = append(list, d)
	}
	p.take()
	if all, has := use(); has {
		for _, i := range open {
			list[i].Use = all
		}
	}
	return list
}
