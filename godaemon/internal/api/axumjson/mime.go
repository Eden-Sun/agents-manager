package axumjson

import (
	"net/http"
	"strings"
)

func isMimeToken(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

func validMimeParams(s string) bool {
	i := 0
	for i < len(s) {
		if s[i] == ' ' {
			i++
			continue
		}
		start := i
		for i < len(s) && isMimeToken(s[i]) {
			i++
		}
		if i == start || i == len(s) || s[i] != '=' {
			return false
		}
		i++
		if i < len(s) && s[i] == '"' {
			i++
			start = i
			for i < len(s) && (s[i] != '"' || i == start) {
				if s[i] < 0x20 || s[i] == 0x7f {
					return false
				}
				i++
			}
			if i == len(s) {
				return false
			}
			i++
			for i < len(s) && s[i] == ' ' {
				i++
			}
			if i < len(s) && s[i] != ';' {
				return false
			}
			i++
			continue
		}
		start = i
		for i < len(s) && isMimeToken(s[i]) {
			i++
		}
		if i < len(s) && (s[i] != ';' || i == start) {
			return false
		}
		i++
	}
	return true
}

func jsonContentType(h http.Header) bool {
	v := h.Get("Content-Type")
	for i := 0; i < len(v); i++ {
		if c := v[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return false
		}
	}
	i := 0
	for i < len(v) && isMimeToken(v[i]) {
		i++
	}
	if i == 0 || i == len(v) || v[i] != '/' {
		return false
	}
	top := v[:i]
	start, plus := i+1, -1
	for i = start; i < len(v) && isMimeToken(v[i]); i++ {
		if v[i] == '+' && i > start {
			plus = i
		}
	}
	end := i
	if end < len(v) && (end == start || v[end] != ';' || !validMimeParams(v[end+1:])) {
		return false
	}
	subtype, suffix := v[start:end], ""
	if plus >= 0 {
		subtype, suffix = v[start:plus], v[plus+1:end]
	}
	return strings.EqualFold(top, "application") && (strings.EqualFold(subtype, "json") || strings.EqualFold(suffix, "json"))
}
