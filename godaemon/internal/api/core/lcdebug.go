package core

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var lcVariant = map[ports.LcErrorKind]string{
	ports.LcNotFound: "NotFound", ports.LcNotFoundValue: "NotFoundValue", ports.LcConflict: "Conflict",
	ports.LcBad: "Bad", ports.LcBadValue: "BadValue", ports.LcUnprocessable: "Unprocessable",
	ports.LcForbidden: "Forbidden", ports.LcUnavailable: "Unavailable", ports.LcUncommitted: "Uncommitted",
	ports.LcUpstream: "Upstream",
}

func lcDebug(err error) string {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return "Upstream(" + axumjson.RustDebug(err.Error()) + ")"
	}
	name := lcVariant[lc.Kind]
	switch lc.Kind {
	case ports.LcNotFound, ports.LcBad, ports.LcUpstream:
		msg := lc.Message
		if msg == "" && lc.Cause != nil {
			msg = lc.Cause.Error()
		}
		return name + "(" + axumjson.RustDebug(msg) + ")"
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
	}
	var b strings.Builder
	b.WriteString(name + "(")
	valueDebug(&b, lc.Body)
	b.WriteString(")")
	return b.String()
}

func valueDebug(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("Null")
	case bool:
		fmt.Fprintf(b, "Bool(%t)", x)
	case string:
		b.WriteString("String(" + axumjson.RustDebug(x) + ")")
	case *string:
		if x == nil {
			b.WriteString("Null")
			return
		}
		valueDebug(b, *x)
	case int:
		fmt.Fprintf(b, "Number(%d)", x)
	case int64:
		fmt.Fprintf(b, "Number(%d)", x)
	case uint32:
		fmt.Fprintf(b, "Number(%d)", x)
	case float64:
		s := strconv.FormatFloat(x, 'f', -1, 64)
		if !strings.ContainsAny(s, ".e") {
			s += ".0"
		}
		b.WriteString("Number(" + s + ")")
	case []string:
		items := make([]any, len(x))
		for i, s := range x {
			items[i] = s
		}
		valueDebug(b, items)
	case []any:
		b.WriteString("Array [")
		for i, item := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			valueDebug(b, item)
		}
		b.WriteString("]")
	case map[string]any:
		b.WriteString("Object {")
		for i, k := range slices.Sorted(maps.Keys(x)) {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(axumjson.RustDebug(k) + ": ")
			valueDebug(b, x[k])
		}
		b.WriteString("}")
	default:
		b.WriteString("String(" + axumjson.RustDebug(fmt.Sprint(x)) + ")")
	}
}
