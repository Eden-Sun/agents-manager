package axumjson

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	badSyntax = "Failed to parse the request body as JSON: "
	badTarget = "Failed to deserialize the JSON body into the target type: "
)

type Variant struct {
	Tag    string
	Rust   string
	Fields []string
}

type TaggedEnum interface {
	SerdeTagged() (name, tag string, variants []Variant)
	SetVariant(tag string, values []string)
}

type content struct {
	key string
	raw []byte
}

type structField struct {
	index    int
	name     string
	optional bool
	defaults bool
}

type structShape struct {
	name   string
	deny   bool
	fields []structField
}

var rawMessage = reflect.TypeOf(json.RawMessage(nil))

func shapeOf(t reflect.Type) structShape {
	shape := structShape{name: t.Name()}
	for i := range t.NumField() {
		f := t.Field(i)
		serde := strings.Split(f.Tag.Get("serde"), ",")
		if f.Name == "_" {
			shape.name = serde[0]
			shape.deny = len(serde) > 1 && serde[1] == "deny_unknown_fields"
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || name == "" || name == "-" {
			continue
		}
		shape.fields = append(shape.fields, structField{index: i, name: name, optional: f.Type.Kind() == reflect.Pointer, defaults: serde[0] == "default"})
	}
	return shape
}

func (s structShape) find(name string) int {
	for i, f := range s.fields {
		if f.name == name {
			return i
		}
	}
	return -1
}

func (s structShape) names() string {
	quoted := make([]string, len(s.fields))
	for i, f := range s.fields {
		quoted[i] = "`" + f.name + "`"
	}
	return oneOf(quoted)
}

func oneOf(quoted []string) string {
	switch len(quoted) {
	case 1:
		return quoted[0]
	case 2:
		return quoted[0] + " or " + quoted[1]
	}
	return "one of " + strings.Join(quoted, ", ")
}

func elementCount(n int) string {
	if n == 1 {
		return "1 element"
	}
	return fmt.Sprintf("%d elements", n)
}

func (d *decoder) value(rv reflect.Value, at *segment) *jsonError {
	return d.track(at, d.decode(rv, at))
}

func (d *decoder) captured(at *segment) ([]byte, *jsonError) {
	d.space()
	start := d.i
	if err := d.anyValue(at); err != nil {
		return nil, err
	}
	return d.s[start:d.i], nil
}

func (d *decoder) decode(rv reflect.Value, at *segment) *jsonError {
	if rv.Type() == rawMessage {
		raw, err := d.captured(at)
		rv.SetBytes(append([]byte(nil), raw...))
		return err
	}
	if enum, ok := rv.Addr().Interface().(TaggedEnum); ok {
		return d.tagged(enum, at)
	}
	c, ok := d.space()
	if rv.Kind() == reflect.Pointer {
		if c == 'n' && rv.Type().Elem().Kind() != reflect.Pointer {
			d.i++
			rv.SetZero()
			return d.ident("ull")
		}
		rv.Set(reflect.New(rv.Type().Elem()))
		return d.value(rv.Elem(), at)
	}
	if !ok {
		return d.failPeek(eofValue)
	}
	numeric := c == '-' || c >= '0' && c <= '9'
	switch kind := rv.Kind(); {
	case kind == reflect.Interface:
		raw, err := d.captured(at)
		if err != nil {
			return err
		}
		v, bad := serdejson.DecodeAny(string(raw))
		if bad != nil {
			return d.fix(dataError("%s", bad.Error()))
		}
		if v != nil {
			rv.Set(reflect.ValueOf(v))
		}
		return nil
	case kind == reflect.String && c == '"':
		s, err := d.text()
		rv.SetString(s)
		return err
	case kind == reflect.String:
		return d.mismatch("a string")
	case kind == reflect.Bool && (c == 't' || c == 'f'):
		rv.SetBool(c == 't')
		return d.skipScalar(c)
	case kind == reflect.Bool:
		return d.mismatch("a boolean")
	case kind == reflect.Slice && c == '[':
		out := reflect.MakeSlice(rv.Type(), 0, 0)
		err := d.nested(func() *jsonError {
			return d.elements(at, func(at *segment, _ int) *jsonError {
				item := reflect.New(rv.Type().Elem()).Elem()
				err := d.value(item, at)
				out = reflect.Append(out, item)
				return err
			})
		}, d.endSeq)
		rv.Set(out)
		return err
	case kind == reflect.Slice:
		return d.mismatch("a sequence")
	case kind == reflect.Map && c == '{':
		rv.Set(reflect.MakeMap(rv.Type()))
		return d.nested(func() *jsonError {
			return d.entries(at, func(at *segment, key string) *jsonError {
				item := reflect.New(rv.Type().Elem()).Elem()
				err := d.value(item, at)
				rv.SetMapIndex(reflect.ValueOf(key), item)
				return err
			})
		}, d.endMap)
	case kind == reflect.Map:
		return d.mismatch("a map")
	case kind == reflect.Struct:
		return d.structure(rv, at, c)
	case numeric:
		n, err := d.number()
		if err != nil {
			return err
		}
		return d.fix(n.store(rv))
	}
	return d.mismatch(rustNumber(rv.Kind()))
}

func rustNumber(k reflect.Kind) string {
	name := k.String()
	for _, p := range [][2]string{{"uint", "u"}, {"int", "i"}, {"float", "f"}} {
		if bits, ok := strings.CutPrefix(name, p[0]); ok {
			return p[1] + bits
		}
	}
	return name
}

func (n number) store(rv reflect.Value) *jsonError {
	expected := rustNumber(rv.Kind())
	invalidValue := func() *jsonError {
		return dataError("invalid value: %s, expected %s", n.unexpected(), expected)
	}
	switch {
	case rv.CanFloat():
		rv.SetFloat(map[byte]float64{'u': float64(n.unsigned), 'i': float64(n.signed), 'f': n.float}[n.kind])
	case n.kind == 'f':
		return invalidType(n.unexpected(), expected)
	case rv.CanInt():
		v := n.signed
		if n.kind == 'u' {
			v = int64(n.unsigned)
		}
		if n.kind == 'u' && v < 0 || rv.OverflowInt(v) {
			return invalidValue()
		}
		rv.SetInt(v)
	case rv.CanUint():
		if n.kind == 'i' || rv.OverflowUint(n.unsigned) {
			return invalidValue()
		}
		rv.SetUint(n.unsigned)
	}
	return nil
}

func (d *decoder) structure(rv reflect.Value, at *segment, c byte) *jsonError {
	shape := shapeOf(rv.Type())
	switch c {
	case '[':
		return d.nested(func() *jsonError { return d.structSeq(rv, at, shape) }, d.endSeq)
	case '{':
		return d.nested(func() *jsonError { return d.structMap(rv, at, shape) }, d.endMap)
	}
	return d.mismatch("struct " + shape.name)
}

func (d *decoder) structSeq(rv reflect.Value, at *segment, shape structShape) *jsonError {
	more := true
	for i, f := range shape.fields {
		var err *jsonError
		if more, err = d.hasElement(i == 0); err != nil {
			return err
		}
		if !more {
			if f.defaults {
				continue
			}
			return dataError("invalid length %d, expected struct %s with %s", i, shape.name, elementCount(len(shape.fields)))
		}
		if err := d.value(rv.Field(f.index), at.at(i)); err != nil {
			return err
		}
	}
	return nil
}

func (d *decoder) structMap(rv reflect.Value, at *segment, shape structShape) *jsonError {
	seen := make([]bool, len(shape.fields))
	for first := true; ; first = false {
		key, more, err := d.nextKey(at, first)
		if err != nil {
			return err
		}
		if !more {
			break
		}
		i := shape.find(key)
		if i < 0 && shape.deny {
			return d.track(at.key(key), dataError("unknown field `%s`, expected %s", key, shape.names()))
		}
		if i >= 0 && seen[i] {
			return dataError("duplicate field `%s`", key)
		}
		if err := d.colon(); err != nil {
			return err
		}
		if i < 0 {
			if err := d.skipValue(); err != nil {
				return d.track(at.key(key), err)
			}
			continue
		}
		seen[i] = true
		if err := d.value(rv.Field(shape.fields[i].index), at.key(key)); err != nil {
			return err
		}
	}
	for i, f := range shape.fields {
		if !seen[i] && !f.defaults && !f.optional {
			return dataError("missing field `%s`", f.name)
		}
	}
	return nil
}

func (d *decoder) variant(at *segment, variants []Variant) (*Variant, *jsonError) {
	c, ok := d.space()
	if !ok {
		return nil, d.track(at, d.failPeek(eofValue))
	}
	if c != '"' {
		return nil, d.track(at, d.mismatch("variant identifier"))
	}
	name, err := d.text()
	if err != nil {
		return nil, d.track(at, err)
	}
	quoted := make([]string, len(variants))
	for i := range variants {
		if variants[i].Tag == name {
			return &variants[i], nil
		}
		quoted[i] = "`" + variants[i].Tag + "`"
	}
	return nil, d.track(at, d.fix(dataError("unknown variant `%s`, expected %s", name, oneOf(quoted))))
}

func (d *decoder) tagged(enum TaggedEnum, at *segment) *jsonError {
	name, tag, variants := enum.SerdeTagged()
	c, ok := d.space()
	if !ok {
		return d.failPeek(eofValue)
	}
	var chosen *Variant
	var contents []content
	keep := func(at *segment, key string) *jsonError {
		raw, err := d.captured(at)
		contents = append(contents, content{key, raw})
		return err
	}
	var err *jsonError
	switch c {
	case '[':
		err = d.nested(func() *jsonError {
			err := d.elements(at, func(at *segment, index int) *jsonError {
				if index > 0 {
					return keep(at, "")
				}
				var err *jsonError
				chosen, err = d.variant(at, variants)
				return err
			})
			if err == nil && chosen == nil {
				err = dataError("missing field `%s`", tag)
			}
			return err
		}, d.endSeq)
	case '{':
		err = d.nested(func() *jsonError { return d.taggedMap(at, tag, variants, &chosen, keep) }, d.endMap)
	default:
		return d.mismatch("internally tagged enum " + name)
	}
	if err != nil {
		return err
	}
	values, err := chosen.values(name, contents, c == '[')
	if err == nil {
		enum.SetVariant(chosen.Tag, values)
	}
	return err
}

func (d *decoder) taggedMap(at *segment, tag string, variants []Variant, chosen **Variant, keep func(*segment, string) *jsonError) *jsonError {
	for first := true; ; first = false {
		key, more, err := d.nextKey(at, first)
		if err != nil {
			return err
		}
		if !more {
			break
		}
		if key == tag && *chosen != nil {
			return dataError("duplicate field `%s`", tag)
		}
		if err := d.colon(); err != nil {
			return err
		}
		if key == tag {
			*chosen, err = d.variant(at.key(key), variants)
		} else {
			err = keep(at.key(key), key)
		}
		if err != nil {
			return err
		}
	}
	if *chosen == nil {
		return dataError("missing field `%s`", tag)
	}
	return nil
}

func contentString(raw []byte) (string, *jsonError) {
	d := newDecoder(raw)
	if raw[0] == '"' {
		return d.text()
	}
	return "", dataError("%s", d.mismatch("a string").message)
}

func (v *Variant) values(enum string, contents []content, seq bool) ([]string, *jsonError) {
	values := make([]string, len(v.Fields))
	seen := make([]bool, len(v.Fields))
	for at, c := range contents {
		for i, name := range v.Fields {
			if seq && i != at || !seq && name != c.key {
				continue
			}
			if seen[i] {
				return nil, dataError("duplicate field `%s`", name)
			}
			seen[i] = true
			var err *jsonError
			if values[i], err = contentString(c.raw); err != nil {
				return nil, err
			}
		}
	}
	for i, name := range v.Fields {
		switch {
		case seen[i]:
		case seq:
			return nil, dataError("invalid length %d, expected struct variant %s::%s with %s", i, enum, v.Rust, elementCount(len(v.Fields)))
		default:
			return nil, dataError("missing field `%s`", name)
		}
	}
	if seq && len(contents) > len(v.Fields) {
		return nil, dataError("invalid length %d, expected %s in sequence", len(contents), elementCount(len(v.Fields)))
	}
	return values, nil
}

func Parse(raw []byte, dst any) Rejection {
	d := newDecoder(raw)
	if err := d.value(reflect.ValueOf(dst).Elem(), nil); err != nil {
		if err.data {
			return Rejection{http.StatusUnprocessableEntity, badTarget + d.path + err.String()}
		}
		return Rejection{http.StatusBadRequest, badSyntax + d.path + err.String()}
	}
	if _, more := d.space(); more {
		return Rejection{http.StatusBadRequest, badSyntax + d.failPeek(trailingChars).String()}
	}
	return Rejection{}
}

func Read(r *http.Request, dst any) (Rejection, error) {
	if !jsonContentType(r.Header) {
		return Rejection{http.StatusUnsupportedMediaType, needsJSON}, nil
	}
	raw, err := readBody(r)
	if err != nil {
		return Rejection{}, err
	}
	if len(raw) > maxBody {
		return Rejection{http.StatusRequestEntityTooLarge, bodyTooLarge}, nil
	}
	return Parse(raw, dst), nil
}

func ReadOptional(r *http.Request, dst any) (Rejection, error) {
	if len(r.Header.Values("Content-Type")) == 0 {
		return Rejection{}, nil
	}
	return Read(r, dst)
}
