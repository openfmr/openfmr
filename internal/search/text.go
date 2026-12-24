package search

import (
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// MaxText is how many characters of a text value are used for matching.
const MaxText = 256

// Normalize prepares text for matching: upper and lower case become the same, accents are
// removed and spaces are tidied.
//
// Accents are only removed from Latin, Greek and Cyrillic letters. In Devanagari and many
// other scripts the same kind of mark is a vowel, and removing it would change the word.
func Normalize(s string) string {
	s = norm.NFD.String(cases.Fold().String(s))
	var b strings.Builder
	plain := false // the last letter was Latin, Greek or Cyrillic
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) {
			if plain {
				continue
			}
		} else {
			plain = unicode.In(r, unicode.Latin, unicode.Greek, unicode.Cyrillic)
		}
		b.WriteRune(r)
	}
	return norm.NFC.String(strings.Join(strings.Fields(b.String()), " "))
}

// cut shortens text to MaxText characters.
func cut(s string) string {
	n := 0
	for i := range s {
		if n == MaxText {
			return s[:i]
		}
		n++
	}
	return s
}
