package introline

import (
	"strings"
	"unicode"
)

const (
	Language = "請用台灣的中文回答。"

	languageStray = 2
	languageStart = 4
)

func IsLanguage(text string) bool {
	got, want := plain(text), plain(Language)
	if len(got) >= languageStart && strings.HasPrefix(string(want), string(got)) {
		return true
	}
	same := common(want, got)
	return len(want)-same <= languageStray && len(got)-same <= languageStray && len(got) <= len(want)+1
}

func StartsLanguage(text string) bool {
	return IsLanguage(text) || strings.HasPrefix(string(plain(Language)), string(plain(text)))
}

func AfterLanguage(text string) (rest string, ok bool) {
	if IsLanguage(text) {
		return "", false
	}
	want, seen, least := plain(Language), 0, 2
	for i, r := range text {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			continue
		}
		if seen >= len(want)-1 && seen <= len(want)+1 {
			if same := common(want, plain(text[:i])); len(want)+seen-2*same < least {
				rest, ok, least = text[i:], true, len(want)+seen-2*same
			}
		}
		seen++
	}
	return rest, ok
}
