package capture

import (
	"strings"
	"unicode"
	"unicode/utf8"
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
