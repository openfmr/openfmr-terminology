package words

import (
	"slices"
	"testing"
)

func TestSplit(t *testing.T) {
	for text, want := range map[string][]string{
		"Fièvre  aiguë (constatation)": {"fievre", "aigue", "constatation"},
		"Hallazgo NÚMERO 5.5 mg/L":     {"hallazgo", "numero", "5", "mg", "l"},
		"Made-up made up":              {"made", "up"},
		"Crohn's Crohn’s":              {"crohns"},
		"Straße, Øresund, żółć":        {"strasse", "oresund", "zolc"},
		"ज्वर हल्का":                   {"ज्वर", "हल्का"}, // vowel signs stay
		"حُمَّى خفيفة":                 {"حمى", "خفيفة"},
		"ПЛЕЧО Йод":                    {"плечо", "иод"},
		"ﬁne １２":                       {"fine", "12"},
		" - ' & | ! :* \\ ":            nil,
	} {
		if got := Split(text); !slices.Equal(got, want) {
			t.Errorf("%q: %q, not %q", text, got, want)
		}
	}
	// Someone who is still typing must find the word, also in scripts that build letters from parts.
	for word, typed := range map[string]string{"결핵": "겨", "ज्वर": "ज्व", "número": "nú"} {
		w, q := Split(word)[0], Split(typed)[0]
		if w[:len(q)] != q {
			t.Errorf("%q does not start with %q", w, q)
		}
	}
}
