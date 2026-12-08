package server

import (
	"strings"
	"unicode/utf8"
)

func hyperAcceptsTarget(target string) bool {
	path, query, _ := strings.Cut(target, "?")
	return utf8.ValidString(target) &&
		!strings.ContainsAny(target, "#<>\x7f") &&
		!strings.Contains(path, "`") &&
		!strings.Contains(query, "\"")
}
