package main

import (
	"reflect"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
)

var requiredInputs = map[reflect.Type][]string{
	reflect.TypeFor[events.GlobalLoop]():  {"Sessions", "Hooks"},
	reflect.TypeFor[events.PaneWatch]():   {"Sessions", "Hooks"},
	reflect.TypeFor[events.Worker]():      {"store", "proc"},
	reflect.TypeFor[events.StatusLines](): {"locks", "proc", "tasks"},
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	return t
}

func requiredOf(t reflect.Type) ([]string, bool) {
	names, ok := requiredInputs[derefType(t)]
	return names, ok
}

func requiredFields(v reflect.Value, path string, names []string) []string {
	for v.Kind() == reflect.Ptr || v.Kind() == reflect.Interface {
		if v.IsNil() {
			if _, ok := allowedNil[path]; ok {
				return nil
			}
			return []string{path + " 是 nil（必要事件輸入）"}
		}
		v = v.Elem()
	}
	var problems []string
	for _, name := range names {
		fp := path + "." + name
		fv := v.FieldByName(name)
		if !fv.IsValid() {
			problems = append(problems, fp+" 不存在（requiredInputs 與型別不一致）")
			continue
		}
		if _, ok := allowedNil[fp]; ok {
			continue
		}
		if fv.IsNil() || isTypedNil(fv) {
			problems = append(problems, fp+" 是 nil（必要事件輸入）")
		}
	}
	return problems
}

func requiredInField(v reflect.Value, path string) ([]string, bool) {
	t := v.Type()
	if names, ok := requiredOf(t); ok {
		return requiredFields(v, path, names), true
	}
	if t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		names, ok := requiredOf(t.Elem())
		if !ok {
			return nil, false
		}
		var problems []string
		for i := 0; i < v.Len(); i++ {
			problems = append(problems, requiredFields(v.Index(i), path+"["+strconv.Itoa(i)+"]", names)...)
		}
		return problems, true
	}
	return nil, false
}
