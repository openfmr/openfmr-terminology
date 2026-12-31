package ecl

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

const a, b, c, d = "111111", "222222", "333333", "444444"

func fill(s string) string {
	return regexp.MustCompile(`\b[ABCD]\b`).ReplaceAllStringFunc(s, func(x string) string {
		return map[string]string{"A": a, "B": b, "C": c, "D": d}[x]
	})
}

func TestParse(t *testing.T) {
	for text, want := range map[string]string{
		"A":                             "{A}",
		" << A |Made-up AND (term| ":    "{<< {A}}",
		"/* why */ <!A":                 "{<! {A}}",
		"^ A":                           "{{A}}",
		"< ^ A":                         "{< {{A}}}",
		"*":                             "{}",
		"A and B , C":                   "{AND [{A} {B} {C}]}",
		"(A OR B) MINUS >> C":           "{MINUS [{OR [{A} {B}]} {>> {C}}]}",
		"< A: B = C":                    "{{< {A}} {{B} {C} false}}",
		"A: B != C, D <> *":             "{{A} {AND [{{B} {C} true} {{D} {} true}]}}",
		"A: {B = C, D = A} OR B = D":    "{{A} {OR [{{AND [{{B} {C} false} {{D} {A} false}]}} {{B} {D} false}]}}",
		"A: (B OR C) = D":               "{{A} {{OR [{B} {C}]} {D} false}}",
		"A: (B = C OR C = D) AND D = A": "{{A} {AND [{OR [{{B} {C} false} {{C} {D} false}]} {{D} {A} false}]}}",
		"A: B = (< C: D = A)":           "{{A} {{B} {{< {C}} {{D} {A} false}} false}}",
	} {
		e, err := Parse(fill(text))
		if got := fmt.Sprint(e); err != nil || got != fill(want) {
			t.Errorf("%s: %v %v, not %s", text, got, err, fill(want))
		}
	}
}

func TestRefuse(t *testing.T) {
	for text, want := range map[string]string{
		"A: [0..1] B = C": "cardinality", "A: [1..3] {B = C}": "cardinality", "A: R B = C": "reverse", "A . B": "dotted",
		"A {{ term = \"x\" }}": "filter", "A {{+HISTORY}}": "filter", "A: B = #5": "number", "A: B >= #5": "number", "A: B = \"x\"": "number", "A: B = true": "number",
		"!!> A": "top", "^R A": "contain", "^ [x] A": "fields", "descendantOf A": "symbols",
	} {
		var e *Error
		if _, err := Parse(fill(text)); !errors.As(err, &e) || !e.Unsupported || !strings.Contains(e.Text, want) {
			t.Errorf("%s: %v", text, err)
		}
	}
	for _, text := range []string{
		"", "A B", "A AND", "A AND B OR C", "A MINUS B MINUS C", "(A", "A)", "<< << A", "< > A", "A: ", "A: B", "A: B = C AND C = D OR D = A",
		"A: {B = C", "A |term", "A || ", "|term| A", "A |x| |y|", "/* A", "12345", "012345678", "A: B = C: D = A", "A; B", "A: B = C MINUS D", "^^A",
	} {
		if e, err := Parse(fill(text)); err == nil {
			t.Errorf("%q was accepted: %v", text, e)
		} else if strings.Contains(err.Error(), a) {
			t.Errorf("the error repeats the expression: %v", err)
		}
	}
	for _, text := range []string{strings.Repeat("(", 5000) + a + strings.Repeat(")", 5000), a + strings.Repeat(" OR "+a, 1000), strings.Repeat("x", maxLength+1)} {
		if _, err := Parse(text); err == nil {
			t.Error("too large, but accepted")
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add(fill("< A |x|: {B = (C OR D), C != *} OR (D = A) /* x */"))
	f.Fuzz(func(_ *testing.T, s string) { _, _ = Parse(s) })
}
