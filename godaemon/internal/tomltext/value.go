package tomltext

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

func parseValue(src string, p int) (int, int, error) {
	if p >= len(src) {
		return 0, 0, fmt.Errorf("tomltext: value expected")
	}
	start := p
	switch src[p] {
	case '"', '\'':
		end, err := stringEnd(src, p)
		return start, end, err
	case '[', '{':
		end, err := nestedEnd(src, p)
		return start, end, err
	}
	end := p
	for end < len(src) && src[end] != '\n' && src[end] != '\r' && src[end] != '#' {
		end++
	}
	trimmed := strings.TrimRight(src[start:end], " \t")
	if trimmed == "" {
		return 0, 0, fmt.Errorf("tomltext: value expected")
	}
	return start, start + len(trimmed), nil
}

func stringEnd(src string, p int) (int, error) {
	q := src[p]
	if strings.HasPrefix(src[p:], strings.Repeat(string(q), 3)) {
		return multilineEnd(src, p+3, q)
	}
	for i := p + 1; i < len(src); i++ {
		switch {
		case src[i] == '\n':
			return 0, fmt.Errorf("tomltext: newline in string")
		case q == '"' && src[i] == '\\':
			i++
		case src[i] == q:
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("tomltext: unterminated string")
}

func multilineEnd(src string, i int, q byte) (int, error) {
	delim := strings.Repeat(string(q), 3)
	for ; i < len(src); i++ {
		if q == '"' && src[i] == '\\' {
			i++
			continue
		}
		if strings.HasPrefix(src[i:], delim) {
			end := i + 3
			for end < len(src) && src[end] == q && end-i < 5 {
				end++
			}
			return end, nil
		}
	}
	return 0, fmt.Errorf("tomltext: unterminated multiline string")
}

func nestedEnd(src string, p int) (int, error) {
	depth := 0
	for i := p; i < len(src); i++ {
		switch src[i] {
		case '"', '\'':
			end, err := stringEnd(src, i)
			if err != nil {
				return 0, err
			}
			i = end - 1
		case '#':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case '[', '{':
			depth++
		case ']', '}':
			depth--
			if depth == 0 {
				return i + 1, nil
			}
		}
	}
	return 0, fmt.Errorf("tomltext: unterminated array or inline table")
}

func decodeScalar(tok string) (any, bool) {
	switch {
	case tok == "true":
		return true, true
	case tok == "false":
		return false, true
	case strings.HasPrefix(tok, `"""`):
		if len(tok) < 6 || !strings.HasSuffix(tok, `"""`) {
			return nil, false
		}
		return unescapeBasic(foldLineEndings(trimFirstNewline(strings.ReplaceAll(tok[3:len(tok)-3], "\r\n", "\n"))))
	case strings.HasPrefix(tok, "'''"):
		if len(tok) < 6 || !strings.HasSuffix(tok, "'''") {
			return nil, false
		}
		return trimFirstNewline(strings.ReplaceAll(tok[3:len(tok)-3], "\r\n", "\n")), true
	case strings.HasPrefix(tok, "'"):
		if len(tok) < 2 || !strings.HasSuffix(tok, "'") {
			return nil, false
		}
		return tok[1 : len(tok)-1], true
	case strings.HasPrefix(tok, "\""):
		s, ok := unescapeBasic(tok[1 : len(tok)-1])
		return s, ok
	case strings.ContainsAny(tok, ".eE") && !strings.HasPrefix(tok, "0x") && !strings.HasPrefix(tok, "0o") && !strings.HasPrefix(tok, "0b"):
		f, err := strconv.ParseFloat(strings.ReplaceAll(tok, "_", ""), 64)
		return f, err == nil
	}
	i, err := strconv.ParseInt(strings.ReplaceAll(tok, "_", ""), 0, 64)
	return i, err == nil
}

func unescapeBasic(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		i++
		if i >= len(s) {
			return "", false
		}
		switch s[i] {
		case 'b':
			b.WriteByte('\b')
		case 't':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		case 'f':
			b.WriteByte('\f')
		case 'r':
			b.WriteByte('\r')
		case '"', '\\':
			b.WriteByte(s[i])
		case 'u', 'U':
			n := 4
			if s[i] == 'U' {
				n = 8
			}
			if i+n > len(s)-1 {
				return "", false
			}
			r, err := strconv.ParseUint(s[i+1:i+1+n], 16, 32)
			if err != nil || !utf8.ValidRune(rune(r)) {
				return "", false
			}
			b.WriteRune(rune(r))
			i += n
		default:
			return "", false
		}
	}
	return b.String(), true
}

func sameValue(old, next string) bool {
	ov, okOld := decodeScalar(old)
	nv, okNew := decodeScalar(next)
	if okOld && okNew {
		return ov == nv
	}
	return strings.TrimSpace(old) == strings.TrimSpace(next)
}

func trimFirstNewline(s string) string {
	if strings.HasPrefix(s, "\r\n") {
		return s[2:]
	}
	return strings.TrimPrefix(s, "\n")
}

func foldLineEndings(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			j := i + 1
			for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\r' || s[j] == '\n') {
				j++
			}
			if j > i+1 && strings.ContainsRune(s[i+1:j], '\n') {
				i = j - 1
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
