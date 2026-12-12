package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var lcVariant = map[ports.LcErrorKind]string{
	ports.LcNotFound:      "NotFound",
	ports.LcNotFoundValue: "NotFoundValue",
	ports.LcConflict:      "Conflict",
	ports.LcBad:           "Bad",
	ports.LcBadValue:      "BadValue",
	ports.LcUnprocessable: "Unprocessable",
	ports.LcForbidden:     "Forbidden",
	ports.LcUnavailable:   "Unavailable",
	ports.LcUncommitted:   "Uncommitted",
	ports.LcUpstream:      "Upstream",
}

func LcDebug(err error) string { return lcDebug(err) }

func lcDebug(err error) string {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return "Upstream(" + rustStrDebug(err.Error()) + ")"
	}
	name, ok := lcVariant[lc.Kind]
	if !ok {
		name = "Upstream"
	}
	switch lc.Kind {
	case ports.LcNotFound, ports.LcBad, ports.LcUpstream:
		return name + "(" + rustStrDebug(lc.Error()) + ")"
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable,
		ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
		return name + "(" + valueDebug(lc.Body) + ")"
	}
	return name + "(" + rustStrDebug(lc.Error()) + ")"
}

func valueDebug(v any) string {
	switch x := v.(type) {
	case nil:
		return "Null"
	case bool:
		return fmt.Sprintf("Bool(%t)", x)
	case string:
		return "String(" + rustStrDebug(x) + ")"
	case float64:
		return "Number(" + numberDisplay(x) + ")"
	case int:
		return "Number(" + strconv.Itoa(x) + ")"
	case int64:
		return "Number(" + strconv.FormatInt(x, 10) + ")"
	case json.Number:
		return "Number(" + x.String() + ")"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = valueDebug(e)
		}
		return "Array [" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = rustStrDebug(k) + ": " + valueDebug(x[k])
		}
		return "Object {" + strings.Join(parts, ", ") + "}"
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "Null"
	}
	var back any
	if json.Unmarshal(raw, &back) != nil {
		return "Null"
	}
	return valueDebug(back)
}

func numberDisplay(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1<<53 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

func rustStrDebug(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range s {
		switch {
		case c == '"':
			b.WriteString(`\"`)
		case c == '\\':
			b.WriteString(`\\`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c == '\t':
			b.WriteString(`\t`)
		case c == 0:
			b.WriteString(`\0`)
		case c == ' ' || unicode.IsPrint(c):
			b.WriteRune(c)
		default:
			fmt.Fprintf(&b, `\u{%x}`, c)
		}
	}
	b.WriteByte('"')
	return b.String()
}
