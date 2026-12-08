package serdejson

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

var (
	jsonMarshalerType = reflect.TypeOf((*json.Marshaler)(nil)).Elem()
	textMarshalerType = reflect.TypeOf((*encoding.TextMarshaler)(nil)).Elem()
	rawMessageType    = reflect.TypeOf(json.RawMessage(nil))
	jsonNumberType    = reflect.TypeOf(json.Number(""))
	pow10Table        [309]float64
)

func init() {
	for i := range pow10Table {
		pow10Table[i], _ = strconv.ParseFloat("1e"+strconv.Itoa(i), 64)
	}
}

func WriteString(buf *bytes.Buffer, s string) {
	buf.WriteByte('"')
	for i := 0; i < len(s); i++ {
		b := s[i]
		switch b {
		case '"':
			buf.WriteString(`\"`)
		case '\\':
			buf.WriteString(`\\`)
		case '\b':
			buf.WriteString(`\b`)
		case '\f':
			buf.WriteString(`\f`)
		case '\n':
			buf.WriteString(`\n`)
		case '\r':
			buf.WriteString(`\r`)
		case '\t':
			buf.WriteString(`\t`)
		default:
			if b < 0x20 {
				fmt.Fprintf(buf, `\u%04x`, b)
			} else {
				buf.WriteByte(b)
			}
		}
	}
	buf.WriteByte('"')
}

type encodeOptions struct {
	sortStruct bool
	pretty     bool
	depth      int
}

func writeIndent(buf *bytes.Buffer, depth int) {
	for i := 0; i < depth; i++ {
		buf.WriteString("  ")
	}
}

func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := encodeValue(&buf, reflect.ValueOf(v), encodeOptions{}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func MarshalString(v any) (string, error) {
	b, err := Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func MarshalSorted(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := encodeValue(&buf, reflect.ValueOf(v), encodeOptions{sortStruct: true}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func MarshalSortedString(v any) (string, error) {
	b, err := MarshalSorted(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func MarshalPretty(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := encodeValue(&buf, reflect.ValueOf(v), encodeOptions{pretty: true}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func MarshalPrettyString(v any) (string, error) {
	b, err := MarshalPretty(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func MarshalPrettySorted(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := encodeValue(&buf, reflect.ValueOf(v), encodeOptions{sortStruct: true, pretty: true}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func MarshalPrettySortedString(v any) (string, error) {
	b, err := MarshalPrettySorted(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func Normalize(raw []byte) ([]byte, error) {
	var parsed any
	if err := Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	return MarshalSorted(parsed)
}

func encodeValue(buf *bytes.Buffer, rv reflect.Value, opts encodeOptions) error {
	if !rv.IsValid() {
		buf.WriteString("null")
		return nil
	}
	for rv.Kind() == reflect.Interface || rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			buf.WriteString("null")
			return nil
		}
		if rv.Kind() == reflect.Pointer && rv.Type() != rawMessageType {
			if handled, err := tryCustomMarshaler(buf, rv, opts); handled || err != nil {
				return err
			}
		}
		rv = rv.Elem()
	}

	if rv.Type() == rawMessageType {
		raw := rv.Bytes()
		if raw == nil {
			buf.WriteString("null")
			return nil
		}
		var parsed any
		if err := Unmarshal(raw, &parsed); err != nil {
			return err
		}
		return encodeValue(buf, reflect.ValueOf(parsed), opts)
	}

	if rv.Type() == jsonNumberType {
		return encodeJSONNumber(buf, rv.String())
	}

	if handled, err := tryCustomMarshaler(buf, rv, opts); handled || err != nil {
		return err
	}

	switch rv.Kind() {
	case reflect.Bool:
		if rv.Bool() {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
		return nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		buf.WriteString(strconv.FormatInt(rv.Int(), 10))
		return nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		buf.WriteString(strconv.FormatUint(rv.Uint(), 10))
		return nil
	case reflect.Float32:
		bits := 32
		if opts.sortStruct {
			bits = 64
		}
		writeSerdeFloat(buf, float64(float32(rv.Float())), bits)
		return nil
	case reflect.Float64:
		writeSerdeFloat(buf, rv.Float(), 64)
		return nil
	case reflect.String:
		WriteString(buf, rv.String())
		return nil
	case reflect.Slice:
		if rv.IsNil() {
			buf.WriteString("null")
			return nil
		}
		return encodeSequence(buf, rv, opts)
	case reflect.Array:
		return encodeSequence(buf, rv, opts)
	case reflect.Map:
		if rv.IsNil() {
			buf.WriteString("null")
			return nil
		}
		return encodeMap(buf, rv, opts)
	case reflect.Struct:
		return encodeStruct(buf, rv, opts)
	case reflect.Invalid, reflect.Complex64, reflect.Complex128, reflect.Chan, reflect.Func, reflect.Interface, reflect.Pointer, reflect.UnsafePointer:
		return fmt.Errorf("serdejson: unsupported type %s", rv.Type())
	default:
		return fmt.Errorf("serdejson: unsupported type %s", rv.Type())
	}
}

func tryCustomMarshaler(buf *bytes.Buffer, rv reflect.Value, opts encodeOptions) (bool, error) {
	if rv.Type() == rawMessageType {
		return false, nil
	}
	if rv.Type().Implements(jsonMarshalerType) {
		if rv.Kind() == reflect.Pointer && rv.IsNil() {
			buf.WriteString("null")
			return true, nil
		}
		raw, err := rv.Interface().(json.Marshaler).MarshalJSON()
		if err != nil {
			return true, err
		}
		var parsed any
		if err := Unmarshal(raw, &parsed); err != nil {
			return true, err
		}
		return true, encodeValue(buf, reflect.ValueOf(parsed), opts)
	}
	if rv.CanAddr() && reflect.PointerTo(rv.Type()).Implements(jsonMarshalerType) {
		raw, err := rv.Addr().Interface().(json.Marshaler).MarshalJSON()
		if err != nil {
			return true, err
		}
		var parsed any
		if err := Unmarshal(raw, &parsed); err != nil {
			return true, err
		}
		return true, encodeValue(buf, reflect.ValueOf(parsed), opts)
	}
	if rv.Type().Implements(textMarshalerType) {
		if rv.Kind() == reflect.Pointer && rv.IsNil() {
			buf.WriteString("null")
			return true, nil
		}
		txt, err := rv.Interface().(encoding.TextMarshaler).MarshalText()
		if err != nil {
			return true, err
		}
		WriteString(buf, string(txt))
		return true, nil
	}
	if rv.CanAddr() && reflect.PointerTo(rv.Type()).Implements(textMarshalerType) {
		txt, err := rv.Addr().Interface().(encoding.TextMarshaler).MarshalText()
		if err != nil {
			return true, err
		}
		WriteString(buf, string(txt))
		return true, nil
	}
	return false, nil
}

func encodeSequence(buf *bytes.Buffer, rv reflect.Value, opts encodeOptions) error {
	n := rv.Len()
	if n == 0 {
		buf.WriteString("[]")
		return nil
	}
	buf.WriteByte('[')
	child := opts
	child.depth++
	for i := 0; i < n; i++ {
		if i > 0 {
			buf.WriteByte(',')
		}
		if opts.pretty {
			buf.WriteByte('\n')
			writeIndent(buf, child.depth)
		}
		if err := encodeValue(buf, rv.Index(i), child); err != nil {
			return err
		}
	}
	if opts.pretty {
		buf.WriteByte('\n')
		writeIndent(buf, opts.depth)
	}
	buf.WriteByte(']')
	return nil
}

type mapEntry struct {
	key string
	val reflect.Value
}

func encodeMap(buf *bytes.Buffer, rv reflect.Value, opts encodeOptions) error {
	entries := make([]mapEntry, 0, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		k, err := mapKeyString(iter.Key())
		if err != nil {
			return err
		}
		entries = append(entries, mapEntry{key: k, val: iter.Value()})
	}
	if len(entries) == 0 {
		buf.WriteString("{}")
		return nil
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].key < entries[j].key
	})
	buf.WriteByte('{')
	child := opts
	child.depth++
	for i, e := range entries {
		if i > 0 {
			buf.WriteByte(',')
		}
		if opts.pretty {
			buf.WriteByte('\n')
			writeIndent(buf, child.depth)
		}
		WriteString(buf, e.key)
		if opts.pretty {
			buf.WriteString(": ")
		} else {
			buf.WriteByte(':')
		}
		if err := encodeValue(buf, e.val, child); err != nil {
			return err
		}
	}
	if opts.pretty {
		buf.WriteByte('\n')
		writeIndent(buf, opts.depth)
	}
	buf.WriteByte('}')
	return nil
}

func mapKeyString(kv reflect.Value) (string, error) {
	if kv.Kind() == reflect.String {
		return kv.String(), nil
	}
	if kv.Type().Implements(textMarshalerType) {
		if kv.Kind() == reflect.Pointer && kv.IsNil() {
			return "", nil
		}
		txt, err := kv.Interface().(encoding.TextMarshaler).MarshalText()
		return string(txt), err
	}
	switch kv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(kv.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.FormatUint(kv.Uint(), 10), nil
	case reflect.Invalid, reflect.Bool, reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128,
		reflect.Array, reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer,
		reflect.Slice, reflect.String, reflect.Struct, reflect.UnsafePointer:
		return "", fmt.Errorf("serdejson: unsupported map key type %s", kv.Type())
	default:
		return "", fmt.Errorf("serdejson: unsupported map key type %s", kv.Type())
	}
}

type structFieldEntry struct {
	name      string
	val       reflect.Value
	omitempty bool
	asString  bool
	tagged    bool
	depth     int
	order     int
}

func encodeStruct(buf *bytes.Buffer, rv reflect.Value, opts encodeOptions) error {
	fields := collectStructFields(rv)
	if opts.sortStruct {
		sort.Slice(fields, func(i, j int) bool {
			return fields[i].name < fields[j].name
		})
	} else {
		sort.Slice(fields, func(i, j int) bool {
			return fields[i].order < fields[j].order
		})
	}
	visible := make([]structFieldEntry, 0, len(fields))
	for _, f := range fields {
		if f.omitempty && isEmptyValue(f.val) {
			continue
		}
		visible = append(visible, f)
	}
	if len(visible) == 0 {
		buf.WriteString("{}")
		return nil
	}
	buf.WriteByte('{')
	child := opts
	child.depth++
	for i, f := range visible {
		if i > 0 {
			buf.WriteByte(',')
		}
		if opts.pretty {
			buf.WriteByte('\n')
			writeIndent(buf, child.depth)
		}
		WriteString(buf, f.name)
		if opts.pretty {
			buf.WriteString(": ")
		} else {
			buf.WriteByte(':')
		}
		if f.asString {
			var sub bytes.Buffer
			if err := encodeValue(&sub, f.val, encodeOptions{sortStruct: opts.sortStruct}); err != nil {
				return err
			}
			WriteString(buf, sub.String())
		} else {
			if err := encodeValue(buf, f.val, child); err != nil {
				return err
			}
		}
	}
	if opts.pretty {
		buf.WriteByte('\n')
		writeIndent(buf, opts.depth)
	}
	buf.WriteByte('}')
	return nil
}

func collectStructFields(rv reflect.Value) []structFieldEntry {
	byName := map[string]structFieldEntry{}
	seq := 0
	var walk func(v reflect.Value, depth int)
	walk = func(v reflect.Value, depth int) {
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			isUnexported := sf.PkgPath != ""
			if isUnexported && !sf.Anonymous {
				continue
			}
			tag := sf.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, opts := parseJSONTag(tag)
			fv := v.Field(i)
			if sf.Anonymous && name == "" {
				ft := sf.Type
				if ft.Kind() == reflect.Pointer {
					if fv.IsNil() {
						continue
					}
					fv = fv.Elem()
					ft = fv.Type()
				}
				if ft.Kind() == reflect.Struct {
					walk(fv, depth+1)
					continue
				}
				if isUnexported {
					continue
				}
			}
			if isUnexported {
				continue
			}
			tagged := name != ""
			if name == "" {
				name = sf.Name
			}
			cand := structFieldEntry{
				name:      name,
				val:       fv,
				omitempty: opts.omitempty,
				asString:  opts.asString,
				tagged:    tagged,
				depth:     depth,
				order:     seq,
			}
			seq++
			if prev, exists := byName[name]; exists {
				if cand.depth < prev.depth || (cand.depth == prev.depth && cand.tagged && !prev.tagged) {
					byName[name] = cand
				}
				continue
			}
			byName[name] = cand
		}
	}
	walk(rv, 0)
	out := make([]structFieldEntry, 0, len(byName))
	for _, f := range byName {
		out = append(out, f)
	}
	return out
}

type jsonTagOpts struct {
	omitempty bool
	asString  bool
}

func parseJSONTag(tag string) (string, jsonTagOpts) {
	if tag == "" {
		return "", jsonTagOpts{}
	}
	parts := strings.Split(tag, ",")
	var opts jsonTagOpts
	for _, p := range parts[1:] {
		switch p {
		case "omitempty":
			opts.omitempty = true
		case "string":
			opts.asString = true
		}
	}
	return parts[0], opts
}

func isEmptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Interface, reflect.Pointer:
		return v.IsNil()
	case reflect.Invalid, reflect.Complex64, reflect.Complex128, reflect.Chan, reflect.Func, reflect.Struct, reflect.UnsafePointer:
		return false
	}
	return false
}

func encodeJSONNumber(buf *bytes.Buffer, s string) error {
	if s == "" {
		return errors.New("serdejson: empty json.Number")
	}
	if s == "-0" {
		buf.WriteString("-0.0")
		return nil
	}
	if !strings.ContainsAny(s, ".eE") {
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			buf.WriteString(strconv.FormatInt(i, 10))
			return nil
		}
		if u, err := strconv.ParseUint(s, 10, 64); err == nil {
			buf.WriteString(strconv.FormatUint(u, 10))
			return nil
		}
	}
	f, err := parseSerdeFloat(s)
	if err != nil {
		return err
	}
	writeSerdeFloat(buf, f, 64)
	return nil
}

func u64Mul10AddOverflow(a, digit uint64) bool {
	const maxDiv10 = math.MaxUint64 / 10
	const maxMod10 = math.MaxUint64 % 10
	return a >= maxDiv10 && (a > maxDiv10 || digit > maxMod10)
}

func i32Mul10AddOverflow(a, digit int32) bool {
	const maxDiv10 = math.MaxInt32 / 10
	const maxMod10 = math.MaxInt32 % 10
	return a >= maxDiv10 && (a > maxDiv10 || digit > maxMod10)
}

func ParseFloat(s string) (float64, error) {
	return parseSerdeFloat(s)
}

func parseSerdeFloat(s string) (float64, error) {
	if s == "" {
		return 0, errors.New("serdejson: empty float")
	}
	i := 0
	n := len(s)
	positive := true
	if s[i] == '-' {
		positive = false
		i++
		if i >= n {
			return 0, fmt.Errorf("serdejson: invalid number %q", s)
		}
	}
	var sig uint64
	var exp int32
	if s[i] == '0' {
		i++
		if i < n && s[i] >= '0' && s[i] <= '9' {
			return 0, fmt.Errorf("serdejson: invalid number %q", s)
		}
	} else if s[i] >= '1' && s[i] <= '9' {
		sig = uint64(s[i] - '0')
		i++
		intOverflow := false
		for i < n && s[i] >= '0' && s[i] <= '9' {
			d := uint64(s[i] - '0')
			if intOverflow || u64Mul10AddOverflow(sig, d) {
				intOverflow = true
				exp++
			} else {
				sig = sig*10 + d
			}
			i++
		}
	} else {
		return 0, fmt.Errorf("serdejson: invalid number %q", s)
	}

	if i < n && s[i] == '.' {
		i++
		fracDigits := 0
		decOverflow := false
		for i < n && s[i] >= '0' && s[i] <= '9' {
			d := uint64(s[i] - '0')
			fracDigits++
			if !decOverflow {
				if u64Mul10AddOverflow(sig, d) {
					decOverflow = true
				} else {
					sig = sig*10 + d
					exp--
				}
			}
			i++
		}
		if fracDigits == 0 {
			return 0, fmt.Errorf("serdejson: invalid number %q", s)
		}
	}

	if i < n && (s[i] == 'e' || s[i] == 'E') {
		i++
		posExp := true
		if i < n && (s[i] == '+' || s[i] == '-') {
			posExp = s[i] == '+'
			i++
		}
		if i >= n || s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("serdejson: invalid number %q", s)
		}
		var e int32
		expOverflow := false
		for i < n && s[i] >= '0' && s[i] <= '9' {
			d := int32(s[i] - '0')
			if expOverflow || i32Mul10AddOverflow(e, d) {
				expOverflow = true
			} else {
				e = e*10 + d
			}
			i++
		}
		if expOverflow {
			if sig != 0 && posExp {
				return 0, fmt.Errorf("serdejson: number out of range %q", s)
			}
			if positive {
				return 0.0, nil
			}
			return math.Copysign(0, -1), nil
		}
		if posExp {
			if exp > 0 && e > math.MaxInt32-exp {
				exp = math.MaxInt32
			} else {
				exp += e
			}
		} else {
			if exp < 0 && -e < math.MinInt32-exp {
				exp = math.MinInt32
			} else {
				exp -= e
			}
		}
	}

	if i != n {
		return 0, fmt.Errorf("serdejson: invalid number %q", s)
	}
	return serdeF64FromParts(positive, sig, exp, s)
}

func serdeF64FromParts(positive bool, sig uint64, exp int32, raw string) (float64, error) {
	f := float64(sig)
	for {
		absExp := int64(exp)
		if absExp < 0 {
			absExp = -absExp
		}
		if absExp < int64(len(pow10Table)) {
			pow := pow10Table[absExp]
			if exp >= 0 {
				f *= pow
				if math.IsInf(f, 0) {
					return 0, fmt.Errorf("serdejson: number out of range %q", raw)
				}
			} else {
				f /= pow
			}
			break
		}
		if f == 0 {
			break
		}
		if exp >= 0 {
			return 0, fmt.Errorf("serdejson: number out of range %q", raw)
		}
		f /= 1e308
		exp += 308
	}
	if positive {
		return f, nil
	}
	return -f, nil
}

func writeSerdeFloat(buf *bytes.Buffer, f float64, bitSize int) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		buf.WriteString("null")
		return
	}
	if math.Signbit(f) {
		buf.WriteByte('-')
		f = math.Abs(f)
	}
	if f == 0 {
		buf.WriteString("0.0")
		return
	}
	sci := strconv.FormatFloat(f, 'e', -1, bitSize)
	eIdx := strings.IndexByte(sci, 'e')
	mantissa := sci[:eIdx]
	exp, _ := strconv.Atoi(sci[eIdx+1:])
	digits := strings.ReplaceAll(mantissa, ".", "")

	minFixed, maxFixed := -5, 15
	if bitSize == 32 {
		minFixed, maxFixed = -6, 12
	}

	if exp >= minFixed && exp <= maxFixed {
		if exp >= 0 {
			intLen := exp + 1
			if intLen >= len(digits) {
				buf.WriteString(digits)
				for i := len(digits); i < intLen; i++ {
					buf.WriteByte('0')
				}
				buf.WriteString(".0")
			} else {
				buf.WriteString(digits[:intLen])
				buf.WriteByte('.')
				buf.WriteString(digits[intLen:])
			}
			return
		}
		buf.WriteString("0.")
		for i := 0; i < -exp-1; i++ {
			buf.WriteByte('0')
		}
		buf.WriteString(digits)
		return
	}

	if len(digits) == 1 {
		buf.WriteString(digits)
	} else {
		buf.WriteByte(digits[0])
		buf.WriteByte('.')
		buf.WriteString(digits[1:])
	}
	if exp >= 0 {
		buf.WriteString("e+")
		buf.WriteString(strconv.Itoa(exp))
	} else {
		buf.WriteByte('e')
		buf.WriteString(strconv.Itoa(exp))
	}
}
