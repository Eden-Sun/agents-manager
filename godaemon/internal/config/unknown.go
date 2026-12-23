package config

import (
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

var retiredKey = regexp.MustCompile(`^projects\.\d+\.(bots\.\d+\.(instruction_files|pool_entry)|executor_(grants|pool)(\..*)?)$|^build\.remote(\..*)?$`)

func unknownKeys(raw []byte) (map[string]bool, error) {
	out := map[string]bool{}
	err := eachUnknownKey(raw, func(indexed, plain string) { out[plain] = true })
	return out, err
}

func warnUnknownKeys(path string, raw []byte) {
	_ = eachUnknownKey(raw, func(indexed, plain string) {
		if !retiredKey.MatchString(indexed) {
			slog.Warn(fmt.Sprintf("%s: unknown key `%s` is ignored (typo? or a newer daemon's field)", path, indexed))
		}
	})
}

func eachUnknownKey(raw []byte, report func(indexed, plain string)) error {
	var tree map[string]any
	if _, err := toml.Decode(string(raw), &tree); err != nil {
		return err
	}
	walkUnknown(tree, reflect.TypeOf(Config{}), nil, nil, report)
	return nil
}

func walkUnknown(v any, t reflect.Type, indexed, plain []string, report func(indexed, plain string)) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
		if t.Kind() == reflect.Struct {
			indexed = append(slices.Clip(indexed), "?")
		}
	}
	switch x := v.(type) {
	case map[string]any:
		var fields map[string]reflect.Type
		if t.Kind() == reflect.Struct {
			fields = map[string]reflect.Type{}
			for i := 0; i < t.NumField(); i++ {
				fields[tomlFieldName(t.Field(i))] = t.Field(i).Type
			}
		} else if t.Kind() != reflect.Map {
			return
		}
		for _, k := range slices.Sorted(maps.Keys(x)) {
			ft, known := fields[k]
			if fields == nil {
				ft, known = t.Elem(), true
			}
			in, pl := append(slices.Clip(indexed), k), append(slices.Clip(plain), k)
			if known {
				walkUnknown(x[k], ft, in, pl, report)
			} else {
				report(strings.Join(in, "."), toml.Key(pl).String())
			}
		}
	case []map[string]any:
		for i, e := range x {
			if t.Kind() == reflect.Slice {
				walkUnknown(e, t.Elem(), append(slices.Clip(indexed), strconv.Itoa(i)), plain, report)
			}
		}
	case []any:
		for i, e := range x {
			if t.Kind() == reflect.Slice {
				walkUnknown(e, t.Elem(), append(slices.Clip(indexed), strconv.Itoa(i)), plain, report)
			}
		}
	}
}
