package translate

import (
	"strings"
	"unicode"
)

func stripFences(text string) string {
	var prose strings.Builder
	rest := text
	for {
		i := strings.Index(rest, "```")
		if i < 0 {
			break
		}
		prose.WriteString(rest[:i])
		prose.WriteByte(' ')
		if j := strings.Index(rest[i+3:], "```"); j >= 0 {
			rest = rest[i+3+j+3:]
		} else {
			rest = ""
		}
	}
	prose.WriteString(rest)
	return prose.String()
}

func isCJK(c rune) bool {
	return (c >= 0x3040 && c <= 0x30FF) || (c >= 0x3400 && c <= 0x9FFF) || (c >= 0xAC00 && c <= 0xD7AF)
}

func isASCIIAlpha(c rune) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

func isURL(w string) bool { return strings.HasPrefix(w, "http://") || strings.HasPrefix(w, "https://") }

func count(words []string) (int, int) {
	latin, cjk := 0, 0
	for _, w := range words {
		if isURL(w) {
			continue
		}
		for _, c := range w {
			if isASCIIAlpha(c) {
				latin++
			} else if isCJK(c) {
				cjk++
			}
		}
	}
	return latin, cjk
}

func ProseStats(text string) (int, int) {
	latin, cjk := 0, 0
	for _, line := range strings.Split(stripFences(text), "\n") {
		for n, tok := range strings.Split(line, "`") {
			if n%2 == 1 {
				continue
			}
			l, c := count(strings.FieldsFunc(tok, unicode.IsSpace))
			latin += l
			cjk += c
		}
	}
	return latin, cjk
}

func englishByCJKRatio(text string, maxCJKMultiple int) bool {
	var clean strings.Builder
	prose := stripFences(text)
	for len(prose) > 0 {
		line := prose
		if i := strings.IndexByte(prose, '\n'); i >= 0 {
			line, prose = prose[:i+1], prose[i+1:]
		} else {
			prose = ""
		}
		inCode := false
		for _, tok := range strings.Split(line, "`") {
			if !inCode {
				clean.WriteString(tok)
			} else {
				clean.WriteByte(' ')
			}
			inCode = !inCode
		}
		if strings.HasSuffix(line, "\n") {
			clean.WriteByte('\n')
		}
	}
	latin, cjk := count(strings.FieldsFunc(clean.String(), unicode.IsSpace))
	return latin >= 20 && cjk*maxCJKMultiple <= latin
}

func IsMostlyEnglish(text string) bool { return englishByCJKRatio(text, 4) }

func IsMostlyEnglishReply(text string) bool { return englishByCJKRatio(text, 10) }

func HasJapaneseKana(text string) bool {
	for _, c := range text {
		if c >= 0x3040 && c <= 0x30FF {
			return true
		}
	}
	return false
}
