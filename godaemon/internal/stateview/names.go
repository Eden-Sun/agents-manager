package stateview

import (
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
)

func rustLower(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == 0x130 {
			b.WriteString("i̇")
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func labelSlug(projectLabel string) string {
	var raw strings.Builder
	for _, c := range rustLower(projectLabel) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			raw.WriteRune(c)
		} else {
			raw.WriteByte('-')
		}
	}
	var collapsed strings.Builder
	prev := byte(0)
	for i := 0; i < raw.Len(); i++ {
		c := raw.String()[i]
		if c == '-' && prev == '-' {
			continue
		}
		collapsed.WriteByte(c)
		prev = c
	}
	slug := strings.Trim(collapsed.String(), "-")
	if slug != "" && !(slug[0] >= 'a' && slug[0] <= 'z') {
		slug = "p" + slug
	}
	return slug
}

func isASCIIAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func AgentName(projectLabel, botID string) string {
	const max = 24
	runes := []rune(strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return r
	}, botID))
	if len(runes) > 6 {
		runes = runes[len(runes)-6:]
	}
	var hash strings.Builder
	for _, r := range runes {
		if r < 0x80 && isASCIIAlnum(byte(r)) {
			hash.WriteRune(r)
		}
	}
	h := hash.String()
	if h == "" {
		h = "bot"
	}
	slug := labelSlug(projectLabel)
	room := max - (len(h) + 1)
	if room < 0 {
		room = 0
	}
	if len(slug) > room {
		slug = strings.TrimRight(slug[:room], "-")
	}
	if slug == "" {
		return "b-" + h
	}
	return slug + "-" + h
}

func ShortChildName(projectLabel, name string) string {
	const herdrNameMax = 24
	const botIDTail = 6
	slug := labelSlug(projectLabel)
	room := herdrNameMax - (botIDTail + 1)
	if len(slug) > room {
		slug = strings.TrimRight(slug[:room], "-")
	}
	if slug == "" {
		slug = "b"
	}
	prefix := slug + "-"
	short := name
	for strings.HasPrefix(short, prefix) {
		after := short[len(prefix):]
		if len(after) < botIDTail {
			break
		}
		tailOK := true
		for i := 0; i < botIDTail; i++ {
			if !isASCIIAlnum(after[i]) {
				tailOK = false
				break
			}
		}
		if !tailOK || len(after) <= botIDTail || after[botIDTail] != '-' {
			break
		}
		suffix := after[botIDTail+1:]
		if !lcaux.ValidBotName(suffix) || len(suffix) >= len(short) {
			break
		}
		short = suffix
	}
	return short
}
