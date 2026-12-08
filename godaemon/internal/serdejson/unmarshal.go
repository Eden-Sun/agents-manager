package serdejson

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxRecursionDepth = 127

var (
	jsonUnmarshalerType = reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()
	textUnmarshalerType = reflect.TypeOf((*encoding.TextUnmarshaler)(nil)).Elem()
)

type UnmarshalOptions struct {
	DenyUnknownFields    bool
	DefaultMissingFields bool
}

func Unmarshal(data []byte, v any) error {
	return UnmarshalWithOptions(data, v, UnmarshalOptions{})
}

func UnmarshalWithOptions(data []byte, v any, opts UnmarshalOptions) error {
	if v == nil {
		return errors.New("serdejson: cannot unmarshal into nil")
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("serdejson: cannot unmarshal into non-pointer %T", v)
	}
	raw, err := readSingleJSONValue(data)
	if err != nil {
		return err
	}
	return unmarshalValue(raw, rv.Elem(), opts)
}

func UnmarshalString(raw string, v any) error {
	return UnmarshalWithOptions([]byte(raw), v, UnmarshalOptions{})
}

func UnmarshalStringWithOptions(raw string, v any, opts UnmarshalOptions) error {
	return UnmarshalWithOptions([]byte(raw), v, opts)
}

func DecodeAny(raw string) (any, error) {
	var out any
	if err := UnmarshalString(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func readSingleJSONValue(data []byte) ([]byte, error) {
	if err := validateJSONStrict(data); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after JSON value")
	}
	return raw, nil
}

func parseHex4(b []byte) (uint16, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var v uint16
	for i := 0; i < 4; i++ {
		c := b[i]
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint16(c - '0')
		case c >= 'a' && c <= 'f':
			v |= uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v |= uint16(c-'A') + 10
		default:
			return 0, false
		}
	}
	return v, true
}

func validateJSONStrict(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("serdejson: invalid UTF-8")
	}
	depth := 0
	inStr := false
	n := len(data)
	for i := 0; i < n; i++ {
		c := data[i]
		if inStr {
			if c == '"' {
				inStr = false
				continue
			}
			if c == '\\' {
				i++
				if i >= n {
					return errors.New("serdejson: unexpected EOF in string escape")
				}
				if data[i] == 'u' {
					code, ok := parseHex4(data[i+1:])
					if !ok {
						return errors.New("serdejson: invalid unicode escape")
					}
					i += 4
					if code >= 0xD800 && code <= 0xDBFF {
						if i+6 >= n || data[i+1] != '\\' || data[i+2] != 'u' {
							return errors.New("serdejson: lone leading surrogate in hex escape")
						}
						low, ok := parseHex4(data[i+3:])
						if !ok || low < 0xDC00 || low > 0xDFFF {
							return errors.New("serdejson: lone leading surrogate in hex escape")
						}
						i += 6
					} else if code >= 0xDC00 && code <= 0xDFFF {
						return errors.New("serdejson: unexpected trailing surrogate in hex escape")
					}
				}
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '[', '{':
			depth++
			if depth > maxRecursionDepth {
				return errors.New("serdejson: recursion limit exceeded")
			}
		case ']', '}':
			if depth > 0 {
				depth--
			}
		}
	}
	return nil
}

func unmarshalValue(raw []byte, rv reflect.Value, opts UnmarshalOptions) error {
	trimmed := bytes.TrimSpace(raw)
	isNull := bytes.Equal(trimmed, []byte("null"))

	if rv.Type() == rawMessageType {
		cp := make([]byte, len(trimmed))
		copy(cp, trimmed)
		rv.SetBytes(cp)
		return nil
	}

	if isNull {
		switch rv.Kind() {
		case reflect.Interface, reflect.Pointer:
			rv.Set(reflect.Zero(rv.Type()))
			return nil
		case reflect.Invalid, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
			reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128,
			reflect.Array, reflect.Chan, reflect.Func, reflect.Map, reflect.Slice, reflect.String, reflect.Struct, reflect.UnsafePointer:
			return fmt.Errorf("serdejson: cannot unmarshal null into %s", rv.Type())
		}
	}

	if rv.CanAddr() && reflect.PointerTo(rv.Type()).Implements(jsonUnmarshalerType) {
		return rv.Addr().Interface().(json.Unmarshaler).UnmarshalJSON(trimmed)
	}
	if rv.Kind() == reflect.Pointer && rv.Type().Implements(jsonUnmarshalerType) {
		if rv.IsNil() {
			rv.Set(reflect.New(rv.Type().Elem()))
		}
		return rv.Interface().(json.Unmarshaler).UnmarshalJSON(trimmed)
	}
	if rv.CanAddr() && reflect.PointerTo(rv.Type()).Implements(textUnmarshalerType) {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		return rv.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s))
	}

	switch rv.Kind() {
	case reflect.Pointer:
		if rv.IsNil() {
			rv.Set(reflect.New(rv.Type().Elem()))
		}
		return unmarshalValue(trimmed, rv.Elem(), opts)
	case reflect.Interface:
		if rv.NumMethod() == 0 {
			if !rv.IsNil() && rv.Elem().Kind() == reflect.Pointer {
				return unmarshalValue(trimmed, rv.Elem(), opts)
			}
			dec := json.NewDecoder(bytes.NewReader(trimmed))
			dec.UseNumber()
			var out any
			if err := dec.Decode(&out); err != nil {
				return err
			}
			if err := validateAnyNumbers(out); err != nil {
				return err
			}
			if out == nil {
				rv.Set(reflect.Zero(rv.Type()))
			} else {
				rv.Set(reflect.ValueOf(out))
			}
			return nil
		}
		return fmt.Errorf("serdejson: cannot unmarshal into non-empty interface %s", rv.Type())
	case reflect.Struct:
		return unmarshalStruct(trimmed, rv, opts)
	case reflect.Slice:
		return unmarshalSlice(trimmed, rv, opts)
	case reflect.Array:
		return unmarshalArray(trimmed, rv, opts)
	case reflect.Map:
		return unmarshalMap(trimmed, rv, opts)
	case reflect.Float32:
		f, err := parseSerdeFloat(string(trimmed))
		if err != nil {
			return err
		}
		rv.SetFloat(float64(float32(f)))
		return nil
	case reflect.Float64:
		f, err := parseSerdeFloat(string(trimmed))
		if err != nil {
			return err
		}
		rv.SetFloat(f)
		return nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		if bytes.Equal(trimmed, []byte("-0")) {
			return fmt.Errorf("serdejson: cannot unmarshal -0 into integer %s", rv.Type())
		}
		return json.Unmarshal(trimmed, rv.Addr().Interface())
	case reflect.Bool, reflect.String:
		return json.Unmarshal(trimmed, rv.Addr().Interface())
	case reflect.Invalid, reflect.Complex64, reflect.Complex128, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		return fmt.Errorf("serdejson: unsupported unmarshal type %s", rv.Type())
	default:
		return fmt.Errorf("serdejson: unsupported unmarshal type %s", rv.Type())
	}
}

func validateAnyNumbers(v any) error {
	switch x := v.(type) {
	case json.Number:
		var buf bytes.Buffer
		return encodeJSONNumber(&buf, x.String())
	case []any:
		for _, elem := range x {
			if err := validateAnyNumbers(elem); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, val := range x {
			if err := validateAnyNumbers(val); err != nil {
				return err
			}
		}
	}
	return nil
}

type decodeFieldSpec struct {
	index      []int
	asString   bool
	hasDefault bool
	isPointer  bool
	tagged     bool
	depth      int
}

func hasSerdeDefaultTag(tag string) bool {
	if tag == "" {
		return false
	}
	for _, part := range strings.Split(tag, ",") {
		if strings.TrimSpace(part) == "default" {
			return true
		}
	}
	return false
}

func collectDecodeFields(t reflect.Type) map[string]decodeFieldSpec {
	byName := map[string]decodeFieldSpec{}
	var walk func(cur reflect.Type, prefix []int, depth int)
	walk = func(cur reflect.Type, prefix []int, depth int) {
		for i := 0; i < cur.NumField(); i++ {
			sf := cur.Field(i)
			isUnexported := sf.PkgPath != ""
			if isUnexported && !sf.Anonymous {
				continue
			}
			tag := sf.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, opts := parseJSONTag(tag)
			idx := make([]int, len(prefix)+1)
			copy(idx, prefix)
			idx[len(prefix)] = i
			if sf.Anonymous && name == "" {
				ft := sf.Type
				if ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				if ft.Kind() == reflect.Struct {
					walk(ft, idx, depth+1)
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
			cand := decodeFieldSpec{
				index:      idx,
				asString:   opts.asString,
				hasDefault: hasSerdeDefaultTag(sf.Tag.Get("serde")),
				isPointer:  sf.Type.Kind() == reflect.Pointer,
				tagged:     tagged,
				depth:      depth,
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
	walk(t, nil, 0)
	return byName
}

func fieldByIndexAlloc(rv reflect.Value, index []int) reflect.Value {
	cur := rv
	for _, i := range index {
		if cur.Kind() == reflect.Pointer {
			if cur.IsNil() {
				cur.Set(reflect.New(cur.Type().Elem()))
			}
			cur = cur.Elem()
		}
		cur = cur.Field(i)
	}
	return cur
}

func unmarshalStruct(raw []byte, rv reflect.Value, opts UnmarshalOptions) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return fmt.Errorf("serdejson: cannot unmarshal non-object into struct %s", rv.Type())
	}

	fields := collectDecodeFields(rv.Type())
	seen := make(map[string]bool, len(fields))

	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := keyTok.(string)
		if !ok {
			return errors.New("serdejson: expected object key string")
		}
		var valRaw json.RawMessage
		if err := dec.Decode(&valRaw); err != nil {
			return err
		}
		spec, exists := fields[key]
		if !exists {
			if opts.DenyUnknownFields {
				return fmt.Errorf("serdejson: unknown field %q", key)
			}
			continue
		}
		if seen[key] {
			return fmt.Errorf("serdejson: duplicate field %q", key)
		}
		seen[key] = true

		fv := fieldByIndexAlloc(rv, spec.index)
		if spec.asString {
			var quoted string
			if err := json.Unmarshal(valRaw, &quoted); err != nil {
				return err
			}
			if err := unmarshalValue([]byte(quoted), fv, opts); err != nil {
				return err
			}
			continue
		}
		if err := unmarshalValue(valRaw, fv, opts); err != nil {
			return err
		}
	}

	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return errors.New("serdejson: expected closing brace")
	}
	if !opts.DefaultMissingFields {
		for name, spec := range fields {
			if !seen[name] && !spec.hasDefault && !spec.isPointer {
				return fmt.Errorf("serdejson: missing field %q", name)
			}
		}
	}
	return nil
}

func unmarshalSlice(raw []byte, rv reflect.Value, opts UnmarshalOptions) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '[' {
		return fmt.Errorf("serdejson: cannot unmarshal non-array into slice %s", rv.Type())
	}
	out := reflect.MakeSlice(rv.Type(), 0, 0)
	for dec.More() {
		var elemRaw json.RawMessage
		if err := dec.Decode(&elemRaw); err != nil {
			return err
		}
		elem := reflect.New(rv.Type().Elem()).Elem()
		if err := unmarshalValue(elemRaw, elem, opts); err != nil {
			return err
		}
		out = reflect.Append(out, elem)
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	rv.Set(out)
	return nil
}

func unmarshalArray(raw []byte, rv reflect.Value, opts UnmarshalOptions) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '[' {
		return fmt.Errorf("serdejson: cannot unmarshal non-array into array %s", rv.Type())
	}
	idx := 0
	n := rv.Len()
	for dec.More() {
		var elemRaw json.RawMessage
		if err := dec.Decode(&elemRaw); err != nil {
			return err
		}
		if idx < n {
			if err := unmarshalValue(elemRaw, rv.Index(idx), opts); err != nil {
				return err
			}
		}
		idx++
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	if idx != n {
		return fmt.Errorf("serdejson: invalid array length %d, expected %d", idx, n)
	}
	return nil
}

func unmarshalMap(raw []byte, rv reflect.Value, opts UnmarshalOptions) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return fmt.Errorf("serdejson: cannot unmarshal non-object into map %s", rv.Type())
	}
	if rv.IsNil() {
		rv.Set(reflect.MakeMap(rv.Type()))
	}
	keyType := rv.Type().Key()
	elemType := rv.Type().Elem()
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		keyStr, ok := keyTok.(string)
		if !ok {
			return errors.New("serdejson: expected map key string")
		}
		var valRaw json.RawMessage
		if err := dec.Decode(&valRaw); err != nil {
			return err
		}
		kv, err := decodeMapKey(keyStr, keyType)
		if err != nil {
			return err
		}
		ev := reflect.New(elemType).Elem()
		if err := unmarshalValue(valRaw, ev, opts); err != nil {
			return err
		}
		rv.SetMapIndex(kv, ev)
	}
	_, err = dec.Token()
	return err
}

func decodeMapKey(s string, kt reflect.Type) (reflect.Value, error) {
	if reflect.PointerTo(kt).Implements(textUnmarshalerType) {
		kv := reflect.New(kt)
		if err := kv.Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s)); err != nil {
			return reflect.Value{}, err
		}
		return kv.Elem(), nil
	}
	switch kt.Kind() {
	case reflect.String:
		kv := reflect.New(kt).Elem()
		kv.SetString(s)
		return kv, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(s, 10, kt.Bits())
		if err != nil {
			return reflect.Value{}, err
		}
		kv := reflect.New(kt).Elem()
		kv.SetInt(n)
		return kv, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		n, err := strconv.ParseUint(s, 10, kt.Bits())
		if err != nil {
			return reflect.Value{}, err
		}
		kv := reflect.New(kt).Elem()
		kv.SetUint(n)
		return kv, nil
	case reflect.Invalid, reflect.Bool, reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128,
		reflect.Array, reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer,
		reflect.Slice, reflect.Struct, reflect.UnsafePointer:
		return reflect.Value{}, fmt.Errorf("serdejson: unsupported map key type %s", kt)
	default:
		return reflect.Value{}, fmt.Errorf("serdejson: unsupported map key type %s", kt)
	}
}
