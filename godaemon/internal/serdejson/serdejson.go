package serdejson

import (
	"bytes"
	"encoding"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
)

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

func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := encodeValue(&buf, reflect.ValueOf(v)); err != nil {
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

func Normalize(raw []byte) ([]byte, error) {
	var parsed any
	if err := Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	return Marshal(parsed)
}

func Unmarshal(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if _, ok := v.(*any); ok {
		dec.UseNumber()
	}
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after JSON value")
	}
	return nil
}

func UnmarshalString(raw string, v any) error {
	return Unmarshal([]byte(raw), v)
}

func DecodeAny(raw string) (any, error) {
	var out any
	if err := UnmarshalString(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func encodeValue(buf *bytes.Buffer, rv reflect.Value) error {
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
			if handled, err := tryCustomMarshaler(buf, rv); handled || err != nil {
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
		return encodeValue(buf, reflect.ValueOf(parsed))
	}

	if rv.Type() == jsonNumberType {
		return encodeJSONNumber(buf, rv.String())
	}

	if handled, err := tryCustomMarshaler(buf, rv); handled || err != nil {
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
		writeSerdeFloat(buf, float64(float32(rv.Float())), 32)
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
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			WriteString(buf, base64.StdEncoding.EncodeToString(rv.Bytes()))
			return nil
		}
		return encodeSequence(buf, rv)
	case reflect.Array:
		return encodeSequence(buf, rv)
	case reflect.Map:
		if rv.IsNil() {
			buf.WriteString("null")
			return nil
		}
		return encodeMap(buf, rv)
	case reflect.Struct:
		return encodeStruct(buf, rv)
	case reflect.Invalid, reflect.Complex64, reflect.Complex128, reflect.Chan, reflect.Func, reflect.Interface, reflect.Pointer, reflect.UnsafePointer:
		return fmt.Errorf("serdejson: unsupported type %s", rv.Type())
	default:
		return fmt.Errorf("serdejson: unsupported type %s", rv.Type())
	}
}

func tryCustomMarshaler(buf *bytes.Buffer, rv reflect.Value) (bool, error) {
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
		return true, encodeValue(buf, reflect.ValueOf(parsed))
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
		return true, encodeValue(buf, reflect.ValueOf(parsed))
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

func encodeSequence(buf *bytes.Buffer, rv reflect.Value) error {
	buf.WriteByte('[')
	n := rv.Len()
	for i := 0; i < n; i++ {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := encodeValue(buf, rv.Index(i)); err != nil {
			return err
		}
	}
	buf.WriteByte(']')
	return nil
}

type mapEntry struct {
	key string
	val reflect.Value
}

func encodeMap(buf *bytes.Buffer, rv reflect.Value) error {
	entries := make([]mapEntry, 0, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		k, err := mapKeyString(iter.Key())
		if err != nil {
			return err
		}
		entries = append(entries, mapEntry{key: k, val: iter.Value()})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].key < entries[j].key
	})
	buf.WriteByte('{')
	for i, e := range entries {
		if i > 0 {
			buf.WriteByte(',')
		}
		WriteString(buf, e.key)
		buf.WriteByte(':')
		if err := encodeValue(buf, e.val); err != nil {
			return err
		}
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
}

func encodeStruct(buf *bytes.Buffer, rv reflect.Value) error {
	fields := collectStructFields(rv)
	sort.Slice(fields, func(i, j int) bool {
		return fields[i].name < fields[j].name
	})
	buf.WriteByte('{')
	written := 0
	for _, f := range fields {
		if f.omitempty && isEmptyValue(f.val) {
			continue
		}
		if written > 0 {
			buf.WriteByte(',')
		}
		WriteString(buf, f.name)
		buf.WriteByte(':')
		if f.asString {
			var sub bytes.Buffer
			if err := encodeValue(&sub, f.val); err != nil {
				return err
			}
			WriteString(buf, sub.String())
		} else {
			if err := encodeValue(buf, f.val); err != nil {
				return err
			}
		}
		written++
	}
	buf.WriteByte('}')
	return nil
}

func collectStructFields(rv reflect.Value) []structFieldEntry {
	byName := map[string]structFieldEntry{}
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
			}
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
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("serdejson: invalid number %q: %w", s, err)
	}
	writeSerdeFloat(buf, f, 64)
	return nil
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

	if exp >= -5 && exp <= 15 {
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
