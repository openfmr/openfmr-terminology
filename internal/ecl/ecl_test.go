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

		"A: [0..1] B = C":                                 "{{A} {{{B} {C} false} 0 1}}",
		"A: [1 to many] { [0..0] B = C, D = A }":          "{{A} {{{AND [{{{B} {C} false} 0 0} {{D} {A} false}]}} 1 -1}}",
		"A: R B = C, D = A":                               "{{A} {AND [{{B} {C} false} {{D} {A} false}]}}",
		"A: B = #5, C >= #-2.50, D != #+1":                "{{A} {AND [{{B} = 5  []} {{C} >= -2.50  []} {{D} != 1  []}]}}",
		"A: B < #5":                                       "{{A} {{B} < 5  []}}",
		`A: B = "x \" y", C != (wild:"a*" "b"), D = TRUE`: `{{A} {AND [{{B} =   [{exact x " y}]} {{C} !=   [{wild a*} {exact b}]} {{D} =  true []}]}}`,
		"A . B . <<C":                                     "{{{A} {B}} {<< {C}}}",
		"(A . B): C = D":                                  "{{{A} {B}} {{C} {D} false}}",
		"!!> (A OR B)":                                    "{!!> {OR [{A} {B}]}}",
		`A {{ term = "x y" }}`:                            "{{A} true [{term = [] <nil> [{match x y}] []}]}",
		`<A {{ c active != 0, definitionStatusId = 900000000000074008 }} {{ d language = (en ES), type = syn }}`: "{{{< {A}} false [{active != [false] <nil> [] []} {definitionStatus = [primitive] <nil> [] []}]} true [{language = [en es] <nil> [] []} {type = [syn] <nil> [] []}]}",
		`A {{ c moduleId = (B C), effectiveTime >= "20200131" }}`:                                                "{{A} false [{moduleId = [] {OR [{B} {C}]} [] []} {effectiveTime >= [20200131] <nil> [] []}]}",
		"A {{ d dialectId = (B (prefer) C) (accept), typeId = <<D, active = true }}":                             "{{A} true [{dialectId = [] <nil> [] [{B preferred} {C acceptable}]} {typeId = [] {<< {D}} [] []} {active = [true] <nil> [] []}]}",
		"A {{+HISTORY}}": "{{A} MAX <nil>}",
		"A {{ + history-min }} OR B {{ + HISTORY (C OR D) }}": "{OR [{{A} MIN <nil>} {{B}  {OR [{C} {D}]}}]}",
		"descendantOrSelfOf A: reverseOf ANY NOT = childOf B": "{{<< {A}} {{} {<! {B}} true}}",
		"top (memberOf A)": "{!!> {{A}}}",
	} {
		e, err := Parse(fill(text))
		if got := fmt.Sprint(e); err != nil || got != fill(want) {
			t.Errorf("%s: %v %v, not %s", text, got, err, fill(want))
		}
	}
}

func TestRefuse(t *testing.T) {
	for text, want := range map[string]string{
		"^R A": "contain", "^ [x] A": "fields", "A: {R B = C}": "reverse", "^A {{ m mapTarget = \"x\" }}": "members",
		"A {{ d active = false }}": "no longer active", "A {{ dialect = en-us }}": "dialect", `A: B = match:"b"`: "match", "A {{ d effectiveTime = \"20200101\" }}": "date", "A {{ d id = 1234567 }}": "number",
	} {
		var e *Error
		if _, err := Parse(fill(text)); !errors.As(err, &e) || !e.Unsupported || !strings.Contains(e.Text, want) {
			t.Errorf("%s: %v", text, err)
		}
	}
	for _, text := range []string{
		"", "A B", "A AND", "A AND B OR C", "A MINUS B MINUS C", "(A", "A)", "<< << A", "< > A", "A: ", "A: B", "A: B = C AND C = D OR D = A",
		"A: {B = C", "A |term", "A || ", "|term| A", "A |x| |y|", "/* A", "12345", "012345678", "A: B = C: D = A", "A; B", "A: B = C MINUS D", "^^A",
		"!!< << A", "A: [1..0] B = C", "A: [1] B = C", "A: [1..2] (B = C, C = D)", "A: [0..1] [0..1] B = C", "A: B > C", "A: B > true", `A: B < "x"`, "A: B = #", "A: B = #x", "A: R B > C",
		"A . B: C = D", "A .", "A {{", "A {{ }}", "A {{ c }}", "A {{ c active }}", "A {{ c active = maybe }}", "A {{ c term = \"x\" }}", "A {{ d term = x }}", `A {{ term = "" }}`, `A {{ term = () }}`,
		"A {{ c effectiveTime = \"2020\" }}", "A {{ c active > 1 }}", "A {{ X active = 1 }}", "A {{ + HISTORY-ALL }}", "A {{ + HISTORY }} {{ c active = 1 }}", "A }}", "A: B NOT C",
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
