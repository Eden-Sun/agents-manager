package ports

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
)

var lcVariant = map[LcErrorKind]string{
	LcNotFound: "NotFound", LcNotFoundValue: "NotFoundValue", LcConflict: "Conflict",
	LcBad: "Bad", LcBadValue: "BadValue", LcUnprocessable: "Unprocessable",
	LcForbidden: "Forbidden", LcUnavailable: "Unavailable", LcUncommitted: "Uncommitted",
	LcUpstream: "Upstream",
}

func LcDebug(err error) string {
	var lc *LcError
	if !errors.As(err, &lc) {
		return "Upstream(" + axumjson.RustDebug(err.Error()) + ")"
	}
	name := lcVariant[lc.Kind]
	switch lc.Kind {
	case LcNotFound, LcBad, LcUpstream:
		msg := lc.Message
		if msg == "" && lc.Cause != nil {
			msg = lc.Cause.Error()
		}
		return name + "(" + axumjson.RustDebug(msg) + ")"
	case LcNotFoundValue, LcConflict, LcBadValue, LcUnprocessable, LcForbidden, LcUnavailable, LcUncommitted:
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
