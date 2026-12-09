package claude

import (
	"strings"
	"unicode"
)

var monthPrefixes = [12]string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}

func MonthNumToken(tok string) (uint32, bool) {
	t := asciiLower(strings.TrimFunc(tok, func(r rune) bool { return !isAlphabetic(r) }))
	if len(t) < 3 {
		return 0, false
	}
	for i, m := range monthPrefixes {
		if strings.HasPrefix(t, m) {
			return uint32(i + 1), true
		}
	}
	return 0, false
}

func isAlphabetic(r rune) bool {
	return unicode.IsLetter(r) || unicode.Is(unicode.Nl, r) || unicode.Is(unicode.Other_Alphabetic, r)
}
