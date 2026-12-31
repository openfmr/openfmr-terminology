// Package ecl reads the Expression Constraint Language of SNOMED CT. It understands the common part of
// version 2.3, and names what it does not support instead of guessing.
package ecl

import (
	"fmt"
	"slices"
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

func (Concept) expr()  {}
func (Any) expr()      {}
func (Walk) expr()     {}
func (Members) expr()  {}
func (Compound) expr() {}
func (Refined) expr()  {}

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
	case "[":
		unsupported("a cardinality")
	case ".":
		unsupported("a dotted attribute")
	case "!!>", "!!<":
		unsupported("the operator top or bottom")
	case "^R":
		unsupported("a search for reference sets that contain a concept")
	case "text", "number", "<=", ">=", "#":
		unsupported("a number or text")
	case "word":
		switch w := strings.ToLower(t.value); w {
		case "true", "false":
			unsupported("a number or text")
		case "r", "reverseof":
			unsupported("a reverse attribute")
		case "and", "or", "minus":
			panic(&Error{Text: fmt.Sprintf("the ECL expression is not clear at character %d: AND, OR and MINUS need brackets when they are used together", t.at)})
		default:
			if strings.HasSuffix(w, "of") || w == "not" || w == "any" || w == "top" || w == "bottom" {
				unsupported("words instead of symbols such as <<")
			}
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
	symbols := []string{"!!>", "!!<", "<<!", ">>!", "<<", ">>", "<!", ">!", "<=", ">=", "<>", "!=", "{{", "<", ">", "=", "^", "*", ":", ",", "(", ")", "{", "}", "[", "]", ".", "#"}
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
			i++
			t.kind = "text"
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
		default:
			for _, x := range symbols {
				if strings.HasPrefix(s[i:], x) {
					t.kind = x
					break
				}
			}
			if t.kind == "" {
				bad(i)
			}
			if t.kind == "{{" { // what is inside has rules of its own
				unsupported("a filter or history supplement")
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
		p.tokens = append(p.tokens, t)
	}
	if len(brackets) > 0 {
		bad(len(s))
	}
	p.tokens = append(p.tokens, token{kind: "end", at: utf8.RuneCountInString(s) + 1})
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
	p.enter()
	defer func() { p.depth-- }()
	t := p.peek()
	if slices.Contains([]string{"<", "<<", "<!", "<<!", ">", ">>", ">!", ">>!"}, t.kind) {
		p.take()
		if k := p.peek().kind; !slices.Contains([]string{"^", "^R", "(", "id", "*", "[", "word", "#"}, k) {
			p.wrong() // two operators need brackets
		}
		return Walk{t.kind, p.sub()}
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
	a := Attribute{Name: p.sub()}
	switch p.peek().kind {
	case "=":
	case "!=", "<>":
		a.Not = true
	case "<", ">":
		unsupported("a number or text")
	default:
		p.wrong()
	}
	p.take()
	a.Value = p.sub()
	return a
}
