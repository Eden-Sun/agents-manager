package config

import (
	"bytes"
	"reflect"
	"strings"

	"github.com/BurntSushi/toml"
)

func exactCase(raw []byte) (string, map[string]any, []string, error) {
	var tree map[string]any
	if _, err := toml.Decode(string(raw), &tree); err != nil {
		return "", nil, nil, err
	}
	var dropped []string
	dropMiscased(tree, reflect.TypeOf(Config{}), nil, &dropped)
	if len(dropped) == 0 {
		return string(raw), tree, nil, nil
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(tree); err != nil {
		return "", nil, nil, err
	}
	return buf.String(), tree, dropped, nil
}

func tomlFieldName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
	if name == "" {
		return f.Name
	}
	return name
}

func dropMiscased(v any, t reflect.Type, path []string, dropped *[]string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch x := v.(type) {
	case map[string]any:
		if t.Kind() == reflect.Struct {
			fields := map[string]reflect.Type{}
			for i := 0; i < t.NumField(); i++ {
				f := t.Field(i)
				fields[tomlFieldName(f)] = f.Type
			}
			for k, sub := range x {
				if ft, ok := fields[k]; ok {
					dropMiscased(sub, ft, append(path[:len(path):len(path)], k), dropped)
					continue
				}
				for name := range fields {
					if strings.EqualFold(name, k) {
						delete(x, k)
						*dropped = append(*dropped, strings.Join(append(path[:len(path):len(path)], k), "."))
						break
					}
				}
			}
		} else if t.Kind() == reflect.Map {
			for k, sub := range x {
				dropMiscased(sub, t.Elem(), append(path[:len(path):len(path)], k), dropped)
			}
		}
	case []map[string]any:
		if t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
			for _, sub := range x {
				dropMiscased(sub, t.Elem(), path, dropped)
			}
		}
	case []any:
		if t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
			for _, sub := range x {
				dropMiscased(sub, t.Elem(), path, dropped)
			}
		}
	}
}
