package tomltext

import (
	"fmt"
	"strings"
)

func EditString(s string) string {
	var single, double, maxSingle, maxDouble int
	var codes, backslash, newline bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\'' {
			single++
			maxSingle = max(maxSingle, single)
		} else {
			single = 0
		}
		if c == '"' {
			double++
			maxDouble = max(maxDouble, double)
		} else {
			double = 0
		}
		switch {
		case c == '\\':
			backslash = true
		case c == '\t':
		case c == '\n':
			newline = true
		case c <= 0x1f || c == 0x7f:
			codes = true
		}
	}
	switch {
	case !codes && !backslash && maxDouble == 0 && !newline:
		return writeBasic(s, false, false)
	case !codes && maxSingle == 0 && !newline:
		return "'" + s + "'"
	case !codes && !backslash && maxDouble <= 2:
		return writeBasic(s, true, newline)
	case !codes && maxSingle <= 2:
		if newline {
			return "'''\n" + s + "'''"
		}
		return "'''" + s + "'''"
	}
	return writeBasic(s, newline, newline)
}

func writeBasic(s string, multiline, newline bool) string {
	delim, allowed := `"`, 0
	if multiline {
		delim, allowed = `"""`, 2
	}
	var out strings.Builder
	out.WriteString(delim)
	if multiline && newline {
		out.WriteByte('\n')
	}
	quotes := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' {
			quotes++
			if quotes > allowed {
				out.WriteString(`\"`)
				quotes = 0
				continue
			}
		} else {
			quotes = 0
		}
		switch {
		case c == '\b':
			out.WriteString(`\b`)
		case c == '\t':
			out.WriteString(`\t`)
		case c == '\n' && !multiline:
			out.WriteString(`\n`)
		case c == '\n':
			out.WriteByte(c)
		case c == '\f':
			out.WriteString(`\f`)
		case c == '\r':
			out.WriteString(`\r`)
		case c == '\\':
			out.WriteString(`\\`)
		case c <= 0x1f || c == 0x7f:
			fmt.Fprintf(&out, `\u%04X`, c)
		default:
			out.WriteByte(c)
		}
	}
	out.WriteString(delim)
	return out.String()
}
