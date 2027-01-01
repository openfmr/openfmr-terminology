// Package words splits names into words for searching. The words of a name and those that someone types go
// through the same steps, so accents, capital letters and forms of the same letter don't matter.
package words

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	maxWord  = 60  // characters; the rest of a longer word is not searched
	maxWords = 200 // of one name
)

// These letters are not split into a letter and an accent by Unicode.
var plain = strings.NewReplacer("ł", "l", "ø", "o", "đ", "d", "ð", "d", "ı", "i", "æ", "ae", "œ", "oe", "þ", "th", "'", "", "’", "", "ʼ", "")

// Split returns the words of a text, each one once, in order.
func Split(text string) []string { return split(text, maxWords) }

// All is like Split, but also returns the last words of a very long text, which are not searched.
func All(text string) []string { return split(text, len(text)) }

func split(text string, most int) []string {
	text = plain.Replace(cases.Fold().String(norm.NFKD.String(text)))
	var all []string
	var one []rune
	end := func() {
		if len(one) > 0 && len(all) < most {
			if w := string(one[:min(len(one), maxWord)]); !slices.Contains(all, w) {
				all = append(all, w)
			}
		}
		one = one[:0]
	}
	for _, r := range text {
		switch {
		case r >= 0x300 && r <= 0x36f || r >= 0x64b && r <= 0x652:
			// An accent, or a vowel sign that Arabic usually leaves out.
		case unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r):
			// Marks are parts of words in many languages, such as the vowels of Hindi.
			one = append(one, r)
		case r == 0x200c || r == 0x200d || r == 0xad:
			// Invisible characters inside words.
		default:
			end()
		}
	}
	end()
	return all
}

// Query writes a tsquery for names in which each of the words is the start of a word.
func Query(words []string) string {
	var b strings.Builder
	for i, w := range words {
		if i > 0 {
			b.WriteString(" & ")
		}
		// Words have only letters, numbers and marks, so nothing in them needs care.
		b.WriteString("'" + w + "':*")
	}
	return b.String()
}
