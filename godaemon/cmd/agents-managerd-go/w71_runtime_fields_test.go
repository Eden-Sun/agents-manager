package main

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
)

func w71Unwired(v reflect.Value, prefix string, core *core, out map[string]string) (seen int) {
	for i := range v.NumField() {
		f, field := v.Field(i), v.Type().Field(i)
		name := prefix + field.Name
		if field.Anonymous {
			name = prefix
		}
		switch {
		case f.Kind() == reflect.Struct:
			if !field.Anonymous {
				name += "."
			}
			seen += w71Unwired(f, name, core, out)
		case !nilable(f.Kind()):
		case f.IsNil():
			seen++
			out[name] = "nil"
		case isTypedNil(f):
			seen++
			out[name] = "typed nil"
		default:
			seen++
			if f.Kind() == reflect.Interface {
				w71Core(f.Elem(), name, core, out)
			}
		}
	}
	return seen
}

func w71Core(v reflect.Value, name string, want *core, out map[string]string) {
	if v.Kind() == reflect.Ptr {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct || v.Type().PkgPath() != reflect.TypeFor[core]().PkgPath() {
		return
	}
	for i := range v.NumField() {
		f := v.Field(i)
		switch {
		case f.Type() == reflect.TypeFor[*core]() && f.Pointer() != reflect.ValueOf(want).Pointer():
			out[name+"/"+v.Type().Field(i).Name] = "another core"
		case f.Kind() == reflect.Struct:
			w71Core(f, name, want, out)
		}
	}
}

func TestEveryFieldOfTheAPIRuntimeIsWiredOrNamedHere(t *testing.T) {
	c := shadowCore(t, nil)
	allowed := map[string]string{"Config": "nil"}
	got := map[string]string{}
	seen := w71Unwired(reflect.ValueOf(&c.api.runtime).Elem(), "", c, got)
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if allowed[name] != got[name] {
			t.Errorf("apicore.Runtime.%s is %s in the assembled core: wire it, or name it here", name, got[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(allowed)) {
		if got[name] == "" {
			t.Errorf("apicore.Runtime.%s is wired now: take it off the list", name)
		}
	}
	if seen < 59 {
		t.Errorf("only %d fields were looked at, the walk no longer reaches the embedded runtimes", seen)
	}
	empty := map[string]string{}
	if w71Unwired(reflect.ValueOf(apicore.Runtime{}), "", c, empty); len(empty) != seen {
		t.Errorf("an empty runtime reports %d of %d fields", len(empty), seen)
	}
}
