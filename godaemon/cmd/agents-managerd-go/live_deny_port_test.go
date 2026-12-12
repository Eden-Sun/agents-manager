package main

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

var denyPortType = reflect.TypeOf((*denyPort)(nil))

func TestLiveAssemblyHoldsNoDenyPort(t *testing.T) {
	opts := liveFixture(t)
	if err := os.WriteFile(config.PathIn(opts.dataDir), []byte("[server]\nlisten='127.0.0.1:45678'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	if c.deny != nil {
		t.Fatal("live core must not carry a deny port")
	}
	var holders []string
	zzFindDeny(reflect.ValueOf(c), "core", map[uintptr]bool{}, 0, &holders)
	if len(holders) != 0 {
		t.Fatalf("live assembly still holds a deny port: %s", strings.Join(holders, ", "))
	}
}

func zzFindDeny(v reflect.Value, path string, seen map[uintptr]bool, depth int, out *[]string) {
	if depth > 12 || !v.IsValid() {
		return
	}
	kind := v.Kind()
	switch {
	case kind == reflect.Ptr:
		if v.IsNil() {
			return
		}
		if v.Type() == denyPortType {
			*out = append(*out, path)
			return
		}
		if seen[v.Pointer()] {
			return
		}
		seen[v.Pointer()] = true
		zzFindDeny(v.Elem(), path, seen, depth+1, out)
	case kind == reflect.Interface:
		if v.IsNil() {
			return
		}
		zzFindDeny(v.Elem(), path, seen, depth+1, out)
	case kind == reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().PkgPath() == "context" && v.Type().Name() == "cancelCtx" && v.Type().Field(i).Name == "done" {
				continue
			}
			zzFindDeny(v.Field(i), fmt.Sprintf("%s.%s", path, v.Type().Field(i).Name), seen, depth+1, out)
		}
	case kind == reflect.Slice || kind == reflect.Array:
		for i := 0; i < v.Len(); i++ {
			zzFindDeny(v.Index(i), fmt.Sprintf("%s[%d]", path, i), seen, depth+1, out)
		}
	case kind == reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			zzFindDeny(iter.Value(), fmt.Sprintf("%s[%v]", path, iter.Key()), seen, depth+1, out)
		}
	}
}
