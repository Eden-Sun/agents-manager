package entry

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxLink     = 2048
	maxPassword = 64
	hidden      = "•••"
)

func Link(link string) bool {
	if len(link) > maxLink || !plain(link) || strings.ContainsAny(link, " \\") {
		return false
	}
	u, err := url.Parse(link)
	return err == nil && u.Hostname() != "" && u.User == nil && u.Scheme == "https"
}

func Password(password string) bool {
	return password != "" && len(password) <= maxPassword && plain(password)
}

func plain(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func Clean(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, text))
}

func joins(r rune) bool {
	return (unicode.IsLetter(r) || unicode.IsNumber(r)) && !unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Bopomofo)
}

func next(text, password string, from int) int {
	first, _ := utf8.DecodeRuneInString(password)
	last, _ := utf8.DecodeLastRuneInString(password)
	for password != "" {
		i := strings.Index(text[from:], password)
		if i < 0 {
			break
		}
		at := from + i
		before, _ := utf8.DecodeLastRuneInString(text[:at])
		after, _ := utf8.DecodeRuneInString(text[at+len(password):])
		if !(joins(before) && joins(first)) && !(joins(last) && joins(after)) {
			return at
		}
		_, size := utf8.DecodeRuneInString(text[at:])
		from = at + size
	}
	return -1
}

func HasPassword(text, password string) bool { return next(text, password, 0) >= 0 }

func Hide(text, link, password string) string {
	if link != "" {
		text = strings.ReplaceAll(text, link, hidden)
	}
	var out strings.Builder
	from := 0
	for at := next(text, password, 0); at >= 0; at = next(text, password, from) {
		out.WriteString(text[from:at])
		out.WriteString(hidden)
		from = at + len(password)
	}
	return out.String() + text[from:]
}
