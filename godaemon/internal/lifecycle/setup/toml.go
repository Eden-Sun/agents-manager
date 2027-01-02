package setup

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tomltext"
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
	return tomltext.EditString(s)
}

type ProfileError struct{ message string }

func (e *ProfileError) Error() string { return e.message }

func profileError(path, detail string) *ProfileError {
	return &ProfileError{message: "Codex profile " + path + "：" + detail + "；拒絕以過期指示啟動"}
}

const developerInstructions = "developer_instructions"

func patchCodexProfile(path, previous, instructions string) (string, *ProfileError) {
	return patchRootString(path, previous, developerInstructions, instructions)
}

func codexProfile(path, previous, instructions, tier string) (string, *ProfileError) {
	updated, err := patchCodexProfile(path, previous, instructions)
	if err != nil {
		return "", err
	}
	return patchRootString(path, updated, "service_tier", tier)
}

func patchRootString(path, previous, key, value string) (string, *ProfileError) {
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
	current, present := decoded[key]
	token := tomlEditString(value)
	if !present {
		newline := "\n"
		if strings.Contains(previous, "\r\n") {
			newline = "\r\n"
		}
		return bom + key + " = " + token + newline + body, nil
	}
	old, isString := current.(string)
	if !isString {
		return "", profileError(path, key+" 必須是字串；請修好這個檔或刪掉它，就會重新產生")
	}
	if old == value {
		return previous, nil
	}
	start, end, ok := rootValueSpan(body, key)
	if !ok {
		return "", profileError(path, "無法安全定位指示欄位，請檢查檔案後重試")
	}
	return bom + body[:start] + token + body[end:], nil
}

const codexEffortKey = "model_reasoning_effort"

func removeRootString(path, previous, key string) (string, *ProfileError) {
	body := strings.TrimPrefix(previous, utf8BOM)
	var decoded map[string]any
	if _, err := toml.Decode(body, &decoded); err != nil {
		return "", profileError(path, "無法解析；請修好這個檔或刪掉它，就會重新產生")
	}
	if _, present := decoded[key]; !present {
		return previous, nil
	}
	start, end, ok := rootValueSpan(body, key)
	if !ok {
		return "", profileError(path, "無法安全定位設定欄位，請檢查檔案後重試")
	}
	first := strings.LastIndexByte(body[:start], '\n') + 1
	return previous[:len(previous)-len(body)] + body[:first] + body[lineEnd(body, end):], nil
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
