package tomltext

import (
	"fmt"
	"regexp"
	"strings"
)

var timeWithoutSeconds = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}[Tt])?\d{2}:\d{2}($|[^:0-9])`)

func CheckTOML10(src string) error {
	src = strings.TrimPrefix(src, "\xef\xbb\xbf")
	fail := func(at int, what string) error {
		return fmt.Errorf("TOML parse error at line %d: %s", strings.Count(src[:at], "\n")+1, what)
	}
	if i := strings.IndexByte(strings.ReplaceAll(src, "\r\n", "  "), '\r'); i >= 0 {
		return fail(i, "bare carriage return")
	}
	var open []byte
	inInline := func() bool { return len(open) > 0 && open[len(open)-1] == '{' }
	last := byte(0)
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			continue
		case c == '\n':
			if inInline() {
				return fail(i, "newline in an inline table")
			}
			continue
		case c == '#':
			i = lineEnd(src, i) - 1
			if src[i] == '\n' {
				i--
			}
			continue
		case c == '"' || c == '\'':
			end, err := stringEnd(src, i)
			if err != nil {
				return fail(i, err.Error())
			}
			for j := i; c == '"' && j < end; j++ {
				if src[j] != '\\' {
					continue
				}
				if j++; src[j] == 'e' || src[j] == 'x' {
					return fail(j, "invalid escape sequence")
				}
			}
			i = end - 1
		case c == '[' || c == '{':
			open = append(open, c)
		case c == ']' || c == '}':
			if c == '}' && last == ',' {
				return fail(i, "trailing comma in an inline table")
			}
			if len(open) > 0 {
				open = open[:len(open)-1]
			}
		case isBare(c):
			end := i
			for end < len(src) && (isBare(src[end]) || strings.IndexByte(":.+", src[end]) >= 0) {
				end++
			}
			if timeWithoutSeconds.MatchString(src[i:end]) {
				return fail(i, "time without seconds")
			}
			i = end - 1
		}
		last = c
	}
	return nil
}
