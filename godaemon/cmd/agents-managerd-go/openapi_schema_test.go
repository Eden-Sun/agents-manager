package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
)

var openAPISchemaKeywords = map[string]bool{
	"type": true, "enum": true, "properties": true, "required": true, "additionalProperties": true,
	"items": true, "oneOf": true, "$ref": true, "description": true,
}

type openAPIDoc struct {
	root map[string]any
}

func decodeJSONNumbers(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("trailing data after the JSON value")
	}
	return v, nil
}

func loadOpenAPIDoc(path string) (*openAPIDoc, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v, err := decodeJSONNumbers(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: top level is not an object", path)
	}
	return &openAPIDoc{root: root}, nil
}

func (d *openAPIDoc) resolve(ref string) (map[string]any, error) {
	rest, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil, fmt.Errorf("only local refs are supported: %s", ref)
	}
	var cur any = d.root
	for _, part := range strings.Split(rest, "/") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("ref %s: %s is not inside an object", ref, part)
		}
		if cur, ok = m[part]; !ok {
			return nil, fmt.Errorf("ref %s: no %s", ref, part)
		}
	}
	out, ok := cur.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("ref %s does not point to an object", ref)
	}
	return out, nil
}

func (d *openAPIDoc) lintSchema(s any, at string, errs *[]string) {
	m, ok := s.(map[string]any)
	if !ok {
		*errs = append(*errs, at+": schema is not an object")
		return
	}
	for k := range m {
		if !openAPISchemaKeywords[k] {
			*errs = append(*errs, fmt.Sprintf("%s: keyword %q is not checked by TestOpenAPITrial", at, k))
		}
	}
	if ref, ok := m["$ref"].(string); ok {
		if _, err := d.resolve(ref); err != nil {
			*errs = append(*errs, at+": "+err.Error())
		}
	}
	if t, ok := m["type"]; ok {
		for _, name := range schemaTypes(t) {
			if !slices.Contains([]string{"object", "array", "string", "integer", "number", "boolean", "null"}, name) {
				*errs = append(*errs, fmt.Sprintf("%s: unknown type %q", at, name))
			}
		}
	}
	if props, ok := m["properties"].(map[string]any); ok {
		for name, p := range props {
			d.lintSchema(p, at+".properties."+name, errs)
		}
		if req, ok := m["required"].([]any); ok {
			for _, r := range req {
				if name, _ := r.(string); props[name] == nil {
					*errs = append(*errs, fmt.Sprintf("%s: required %v is not a declared property", at, r))
				}
			}
		}
	}
	if ap, ok := m["additionalProperties"].(map[string]any); ok {
		d.lintSchema(ap, at+".additionalProperties", errs)
	}
	if items, ok := m["items"]; ok {
		d.lintSchema(items, at+".items", errs)
	}
	if alts, ok := m["oneOf"].([]any); ok {
		for i, alt := range alts {
			d.lintSchema(alt, fmt.Sprintf("%s.oneOf[%d]", at, i), errs)
		}
	}
}

func schemaTypes(t any) []string {
	switch x := t.(type) {
	case string:
		return []string{x}
	case []any:
		out := make([]string, 0, len(x))
		for _, v := range x {
			s, _ := v.(string)
			out = append(out, s)
		}
		return out
	}
	return nil
}

func jsonTypeOf(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		if strings.ContainsAny(x.String(), ".eE") {
			return "number"
		}
		return "integer"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return fmt.Sprintf("%T", v)
}

func typeAllowed(allowed []string, got string) bool {
	return slices.Contains(allowed, got) || (got == "integer" && slices.Contains(allowed, "number"))
}

func (d *openAPIDoc) validate(s any, v any, at string, errs *[]string) {
	m, ok := s.(map[string]any)
	if !ok {
		*errs = append(*errs, at+": schema is not an object")
		return
	}
	if ref, ok := m["$ref"].(string); ok {
		target, err := d.resolve(ref)
		if err != nil {
			*errs = append(*errs, at+": "+err.Error())
			return
		}
		d.validate(target, v, at, errs)
		return
	}
	if alts, ok := m["oneOf"].([]any); ok {
		var matched []int
		var firstErrs []string
		rank := func(sub []string) int {
			if strings.HasPrefix(sub[0], at+": is ") {
				return len(sub) + 1000
			}
			return len(sub)
		}
		for i, alt := range alts {
			var sub []string
			d.validate(alt, v, at, &sub)
			if len(sub) == 0 {
				matched = append(matched, i)
			} else if firstErrs == nil || rank(sub) < rank(firstErrs) {
				firstErrs = sub
			}
		}
		switch {
		case len(matched) == 0:
			*errs = append(*errs, fmt.Sprintf("%s: matches none of %d oneOf alternatives; closest: %s", at, len(alts), strings.Join(firstErrs, "; ")))
		case len(matched) > 1:
			*errs = append(*errs, fmt.Sprintf("%s: matches oneOf alternatives %v, want exactly one", at, matched))
		}
	}
	got := jsonTypeOf(v)
	if t, ok := m["type"]; ok && !typeAllowed(schemaTypes(t), got) {
		*errs = append(*errs, fmt.Sprintf("%s: is %s, want %v", at, got, schemaTypes(t)))
		return
	}
	if enum, ok := m["enum"].([]any); ok && !slices.ContainsFunc(enum, func(e any) bool { return e == v }) {
		*errs = append(*errs, fmt.Sprintf("%s: %v is not one of %v", at, v, enum))
	}
	switch x := v.(type) {
	case map[string]any:
		props, _ := m["properties"].(map[string]any)
		if req, ok := m["required"].([]any); ok {
			for _, r := range req {
				name, _ := r.(string)
				if _, ok := x[name]; !ok {
					*errs = append(*errs, fmt.Sprintf("%s: missing required %q", at, name))
				}
			}
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if p, ok := props[k]; ok {
				d.validate(p, x[k], at+"."+k, errs)
				continue
			}
			switch ap := m["additionalProperties"].(type) {
			case bool:
				if !ap {
					*errs = append(*errs, fmt.Sprintf("%s: unexpected property %q", at, k))
				}
			case map[string]any:
				d.validate(ap, x[k], at+"."+k, errs)
			}
		}
	case []any:
		if items, ok := m["items"]; ok {
			for i, e := range x {
				d.validate(items, e, fmt.Sprintf("%s[%d]", at, i), errs)
			}
		}
	}
}

func TestOpenAPITrialValidator(t *testing.T) {
	doc := &openAPIDoc{root: map[string]any{"components": map[string]any{"schemas": map[string]any{
		"Thing": map[string]any{
			"type":                 "object",
			"required":             []any{"id", "n"},
			"additionalProperties": false,
			"properties": map[string]any{
				"id":   map[string]any{"type": "string"},
				"n":    map[string]any{"type": "integer"},
				"f":    map[string]any{"type": "number"},
				"mode": map[string]any{"type": []any{"string", "null"}, "enum": []any{"a", "b", nil}},
				"tags": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"env":  map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
				"run":  map[string]any{"oneOf": []any{map[string]any{"type": "null"}, map[string]any{"type": "object"}}},
			},
		},
	}}}}
	ref := map[string]any{"$ref": "#/components/schemas/Thing"}
	cases := []struct {
		body string
		want string
	}{
		{`{"id":"x","n":1,"f":1,"mode":null,"tags":["a"],"env":{"K":"v"},"run":null}`, ""},
		{`{"id":"x","n":1,"f":1.5,"mode":"b","run":{}}`, ""},
		{`{"id":"x"}`, `missing required "n"`},
		{`{"id":"x","n":1.5}`, "$.n: is number, want [integer]"},
		{`{"id":"x","n":1,"extra":true}`, `unexpected property "extra"`},
		{`{"id":"x","n":1,"mode":"c"}`, "c is not one of"},
		{`{"id":"x","n":1,"tags":[1]}`, "$.tags[0]: is integer"},
		{`{"id":"x","n":1,"env":{"K":2}}`, "$.env.K: is integer"},
		{`{"id":"x","n":1,"run":[]}`, "matches none of 2 oneOf"},
		{`[]`, "is array, want [object]"},
	}
	for _, c := range cases {
		v, err := decodeJSONNumbers([]byte(c.body))
		if err != nil {
			t.Fatal(err)
		}
		var errs []string
		doc.validate(ref, v, "$", &errs)
		joined := strings.Join(errs, "\n")
		if c.want == "" && joined != "" {
			t.Errorf("%s: unexpected errors:\n%s", c.body, joined)
		}
		if c.want != "" && !strings.Contains(joined, c.want) {
			t.Errorf("%s: want an error containing %q, got:\n%s", c.body, c.want, joined)
		}
	}
	var errs []string
	doc.validate(map[string]any{"oneOf": []any{map[string]any{"type": "object"}, map[string]any{"type": "object"}}}, map[string]any{}, "$", &errs)
	if len(errs) != 1 || !strings.Contains(errs[0], "want exactly one") {
		t.Errorf("ambiguous oneOf: %v", errs)
	}
	errs = nil
	doc.lintSchema(map[string]any{"type": "object", "minProperties": 1, "required": []any{"x"}, "properties": map[string]any{}}, "$", &errs)
	if len(errs) != 2 {
		t.Errorf("lint should flag the unknown keyword and the undeclared required property: %v", errs)
	}
}
