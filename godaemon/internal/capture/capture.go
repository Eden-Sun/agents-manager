package capture

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

func isElapsedToken(s string) bool {
	num, ok := strings.CutSuffix(s, "s")
	if !ok {
		num, ok = strings.CutSuffix(s, "m")
	}
	if !ok {
		num, ok = strings.CutSuffix(s, "h")
	}
	if !ok || num == "" {
		return false
	}
	for _, c := range num {
		if !('0' <= c && c <= '9' || c == '.') {
			return false
		}
	}
	return true
}

func isAlphanumeric(r rune) bool {
	return unicode.IsLetter(r) || unicode.Is(unicode.Other_Alphabetic, r) || unicode.IsNumber(r)
}

func IsActivityShape(s string) bool {
	body := s
	if r, size := utf8.DecodeRuneInString(s); s != "" && !isAlphanumeric(r) {
		body = strings.TrimLeftFunc(s[size:], unicode.IsSpace)
	}
	verb, tail, ok := strings.Cut(body, "… (")
	if !ok || verb == "" || strings.ContainsFunc(verb, unicode.IsSpace) {
		return false
	}
	at := strings.LastIndex(tail, ")")
	if at < 0 {
		return false
	}
	inner := tail[:at]
	if strings.Contains(inner, "tokens") {
		return true
	}
	for _, t := range strings.FieldsFunc(inner, func(r rune) bool { return unicode.IsSpace(r) || r == '·' }) {
		if isElapsedToken(strings.TrimSpace(t)) {
			return true
		}
	}
	return false
}

func IsShredded(text string) bool {
	var lines []string
	for _, l := range composer.Lines(text) {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) < 6 {
		return false
	}
	longest, narrow := 0, 0
	for _, l := range lines {
		n := utf8.RuneCountInString(l)
		longest = max(longest, n)
		if n <= 2 {
			narrow++
		}
	}
	if longest <= 6 {
		return true
	}
	return narrow*10 >= len(lines)*7
}
