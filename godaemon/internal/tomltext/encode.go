package tomltext

import (
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

func Encode(v any) (string, error) {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return "", fmt.Errorf("tomltext: Encode wants a struct, got %s", rv.Kind())
	}
	var out strings.Builder
	if err := encodeTable(&out, nil, rv, false); err != nil {
		return "", err
	}
	return out.String(), nil
}

type field struct {
	name string
	val  reflect.Value
}

func structFields(rv reflect.Value) []field {
	var fields []field
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		if !sf.IsExported() {
			continue
		}
		name, opts, _ := strings.Cut(sf.Tag.Get("toml"), ",")
		omitDefault := ""
		if name == "-" {
			continue
		}
		if name == "" {
			name = sf.Name
		}
		fv := rv.Field(i)
		if fv.Kind() == reflect.Pointer {
			if fv.IsNil() {
				continue
			}
			fv = fv.Elem()
		}
		for _, opt := range strings.Split(opts, ",") {
			if v, ok := strings.CutPrefix(opt, "omitdefault="); ok {
				omitDefault = v
			}
		}
		if strings.Contains(opts, "omitempty") && isEmpty(fv) {
			continue
		}
		if omitDefault != "" {
			tok, err := inline(fv)
			if err == nil && tok == omitDefault {
				continue
			}
		}
		fields = append(fields, field{name: name, val: fv})
	}
	return fields
}

func isEmpty(v reflect.Value) bool {
	k := v.Kind()
	if k == reflect.Slice || k == reflect.Map || k == reflect.String {
		return v.Len() == 0
	}
	return k == reflect.Bool && !v.Bool()
}

func isTableValue(v reflect.Value) bool {
	return v.Kind() == reflect.Struct || v.Kind() == reflect.Map
}

func isArrayOfTables(v reflect.Value) bool {
	return v.Kind() == reflect.Slice && v.Len() > 0 && v.Index(0).Kind() == reflect.Struct
}

func encodeTable(out *strings.Builder, path []string, rv reflect.Value, header bool) error {
	var kvs, subs []field
	for _, f := range structFields(rv) {
		if isTableValue(f.val) || isArrayOfTables(f.val) {
			subs = append(subs, f)
		} else {
			kvs = append(kvs, f)
		}
	}
	if header && len(path) > 0 && (len(kvs) > 0 || len(subs) == 0) {
		startBlock(out)
		out.WriteString("[" + joinKey(path) + "]\n")
	}
	for _, f := range kvs {
		tok, err := inlineOrMultiline(f.val)
		if err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
		out.WriteString(keyText(f.name) + " = " + tok + "\n")
	}
	for _, f := range subs {
		sub := append(append([]string{}, path...), f.name)
		if f.val.Kind() == reflect.Map {
			if err := encodeMap(out, sub, f.val); err != nil {
				return err
			}
			continue
		}
		if isTableValue(f.val) {
			if err := encodeTable(out, sub, f.val, true); err != nil {
				return err
			}
			continue
		}
		for i := 0; i < f.val.Len(); i++ {
			startBlock(out)
			out.WriteString("[[" + joinKey(sub) + "]]\n")
			if err := encodeTable(out, sub, f.val.Index(i), false); err != nil {
				return err
			}
		}
	}
	return nil
}

func startBlock(out *strings.Builder) {
	if out.Len() > 0 {
		out.WriteString("\n")
	}
}

func joinKey(path []string) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = keyText(p)
	}
	return strings.Join(parts, ".")
}

func keyText(k string) string {
	if k != "" && strings.IndexFunc(k, func(r rune) bool { return r > 0x7f || !isBare(byte(r)) }) < 0 {
		return k
	}
	return EditString(k)
}

func inlineOrMultiline(v reflect.Value) (string, error) {
	v = deref(v)
	if v.Kind() == reflect.Slice && v.Len() > 1 {
		var b strings.Builder
		b.WriteString("[\n")
		for i := 0; i < v.Len(); i++ {
			tok, err := inline(v.Index(i))
			if err != nil {
				return "", err
			}
			b.WriteString("    " + tok + ",\n")
		}
		b.WriteString("]")
		return b.String(), nil
	}
	return inline(v)
}

func inline(v reflect.Value) (string, error) {
	k := v.Kind()
	switch {
	case k == reflect.Pointer || k == reflect.Interface:
		if v.IsNil() {
			return "", fmt.Errorf("tomltext: nil value")
		}
		return inline(v.Elem())
	case k == reflect.String:
		return EditString(v.String()), nil
	case k == reflect.Bool:
		return strconv.FormatBool(v.Bool()), nil
	case isSigned(k):
		return strconv.FormatInt(v.Int(), 10), nil
	case isUnsigned(k):
		return strconv.FormatUint(v.Uint(), 10), nil
	case k == reflect.Float32 || k == reflect.Float64:
		return formatFloat(v.Float()), nil
	case k == reflect.Slice:
		parts := make([]string, v.Len())
		for i := range parts {
			tok, err := inline(v.Index(i))
			if err != nil {
				return "", err
			}
			parts[i] = tok
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	}
	return "", fmt.Errorf("tomltext: unsupported kind %s", k)
}

func isSigned(k reflect.Kind) bool {
	return k >= reflect.Int && k <= reflect.Int64
}

func isUnsigned(k reflect.Kind) bool {
	return k >= reflect.Uint && k <= reflect.Uint64
}

func formatFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

func encodeMap(out *strings.Builder, path []string, m reflect.Value) error {
	keys := m.MapKeys()
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	var kvs, subs []reflect.Value
	for _, k := range keys {
		if v := deref(m.MapIndex(k)); v.Kind() == reflect.Map {
			subs = append(subs, k)
		} else if v.IsValid() {
			kvs = append(kvs, k)
		}
	}
	if len(kvs) > 0 || len(subs) == 0 {
		startBlock(out)
		out.WriteString("[" + joinKey(path) + "]\n")
	}
	for _, k := range kvs {
		tok, err := inlineOrMultiline(deref(m.MapIndex(k)))
		if err != nil {
			return fmt.Errorf("%s: %w", k.String(), err)
		}
		out.WriteString(keyText(k.String()) + " = " + tok + "\n")
	}
	for _, k := range subs {
		if err := encodeMap(out, append(append([]string{}, path...), k.String()), deref(m.MapIndex(k))); err != nil {
			return err
		}
	}
	return nil
}

func deref(v reflect.Value) reflect.Value {
	for v.IsValid() && (v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer) {
		if v.IsNil() {
			return reflect.Value{}
		}
		v = v.Elem()
	}
	return v
}
