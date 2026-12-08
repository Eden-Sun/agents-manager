package setup

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

const utf8BOM = "\xef\xbb\xbf"

func TOMLBasicString(s string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, c := range s {
		switch c {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		default:
			if c < 0x20 || c == 0x7f {
				fmt.Fprintf(&out, `\u%04X`, c)
			} else {
				out.WriteRune(c)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}

func tomlEditString(s string) string {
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
		return tomlWriteBasic(s, false, false)
	case !codes && maxSingle == 0 && !newline:
		return "'" + s + "'"
	case !codes && !backslash && maxDouble <= 2:
		return tomlWriteBasic(s, true, newline)
	case !codes && maxSingle <= 2:
		if newline {
			return "'''\n" + s + "'''"
		}
		return "'''" + s + "'''"
	}
	return tomlWriteBasic(s, newline, newline)
}

func tomlWriteBasic(s string, multiline, newline bool) string {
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

type ProfileError struct{ message string }

func (e *ProfileError) Error() string { return e.message }

func profileError(path, detail string) *ProfileError {
	return &ProfileError{message: "Codex profile " + path + "：" + detail + "；拒絕以過期指示啟動"}
}

const developerInstructions = "developer_instructions"

func patchCodexProfile(path, previous, instructions string) (string, *ProfileError) {
	bom, body := "", previous
	if rest, ok := strings.CutPrefix(previous, utf8BOM); ok {
		bom, body = utf8BOM, rest
	}
	var decoded map[string]any
	if _, err := toml.Decode(body, &decoded); err != nil || !utf8.ValidString(body) {
		line := 1
		var parse toml.ParseError
		if errors.As(err, &parse) {
			line = parse.Position.Line
		}
		return "", profileError(path, fmt.Sprintf("第 %d 行無法解析；請修好這個檔或刪掉它，就會重新產生", line))
	}
	current, present := decoded[developerInstructions]
	token := tomlEditString(instructions)
	if !present {
		newline := "\n"
		if strings.Contains(previous, "\r\n") {
			newline = "\r\n"
		}
		return bom + developerInstructions + " = " + token + newline + body, nil
	}
	value, isString := current.(string)
	if !isString {
		return "", profileError(path, "developer_instructions 必須是字串；請修好這個檔或刪掉它，就會重新產生")
	}
	if value == instructions {
		return previous, nil
	}
	start, end, ok := rootValueSpan(body, developerInstructions)
	if !ok {
		return "", profileError(path, "無法安全定位指示欄位，請檢查檔案後重試")
	}
	return bom + body[:start] + token + body[end:], nil
}

func rootValueSpan(doc, key string) (int, int, bool) {
	i := 0
	for i < len(doc) {
		switch c := doc[i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == '#':
			i = lineEnd(doc, i)
		case c == '[':
			return 0, 0, false
		default:
			keyStart := i
			for i < len(doc) && doc[i] != '=' {
				if doc[i] == '"' || doc[i] == '\'' {
					i = skipTOMLString(doc, i)
				} else {
					i++
				}
			}
			if i >= len(doc) {
				return 0, 0, false
			}
			name := strings.TrimSpace(doc[keyStart:i])
			i++
			for i < len(doc) && (doc[i] == ' ' || doc[i] == '\t') {
				i++
			}
			valueStart := i
			i = skipTOMLValue(doc, i)
			if name == key || name == `"`+key+`"` || name == "'"+key+"'" {
				return valueStart, i, true
			}
			i = lineEnd(doc, i)
		}
	}
	return 0, 0, false
}

func lineEnd(doc string, i int) int {
	if n := strings.IndexByte(doc[i:], '\n'); n >= 0 {
		return i + n + 1
	}
	return len(doc)
}

func skipTOMLString(doc string, i int) int {
	q := doc[i]
	triple := strings.Repeat(string(q), 3)
	multiline := strings.HasPrefix(doc[i:], triple)
	if multiline {
		i += 3
	} else {
		i++
	}
	for i < len(doc) {
		switch {
		case q == '"' && doc[i] == '\\':
			i += 2
		case multiline && strings.HasPrefix(doc[i:], triple):
			i += 3
			for i < len(doc) && doc[i] == q {
				i++
			}
			return i
		case !multiline && doc[i] == q:
			return i + 1
		default:
			i++
		}
	}
	return len(doc)
}

func skipTOMLValue(doc string, i int) int {
	if i < len(doc) && (doc[i] == '"' || doc[i] == '\'') {
		return skipTOMLString(doc, i)
	}
	depth := 0
	for i < len(doc) {
		switch doc[i] {
		case '"', '\'':
			i = skipTOMLString(doc, i)
			continue
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		case '#':
			if depth == 0 {
				return i
			}
			i = lineEnd(doc, i)
			continue
		case '\n', '\r':
			if depth == 0 {
				return i
			}
		}
		i++
	}
	return i
}
