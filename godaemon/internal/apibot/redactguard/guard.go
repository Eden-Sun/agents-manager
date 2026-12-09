package redactguard

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"unsafe"
)

const Sentinel = "SENTINEL-ZZ-REDACT"

type Entry struct {
	Name   string
	Type   reflect.Type
	Exempt string
}

func Of[T any](name string) Entry {
	return Entry{Name: name, Type: reflect.TypeOf((*T)(nil)).Elem()}
}

func Exempt[T any](name, reason string) Entry {
	return Entry{Name: name, Type: reflect.TypeOf((*T)(nil)).Elem(), Exempt: reason}
}

func Check(t testing.TB, dir string, entries []Entry) {
	t.Helper()
	declared, err := exportedTypeNames(dir)
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	for _, e := range entries {
		registered[e.Name] = true
	}
	for _, name := range declared {
		if !registered[name] {
			t.Errorf("exported type %s has no redaction guard entry; add it to the registry and make its String/LogValue print lengths only", name)
		}
	}
	for _, e := range entries {
		if !contains(declared, e.Name) {
			t.Errorf("redaction guard entry %s is not an exported type of the package", e.Name)
		}
		if e.Exempt != "" {
			continue
		}
		for _, sample := range samples(e.Type) {
			for surface, text := range surfacesOf(sample) {
				if strings.Contains(text, Sentinel) {
					t.Errorf("%s leaked the sentinel through %s: %s", e.Name, surface, excerpt(text))
				}
			}
		}
	}
}

func samples(rt reflect.Type) []any {
	v := reflect.New(rt).Elem()
	fill(v, 0)
	if rt.Kind() == reflect.Interface {
		return []any{v.Interface()}
	}
	return []any{v.Interface(), v.Addr().Interface()}
}

func surfacesOf(x any) map[string]string {
	var jsonBuf, textBuf bytes.Buffer
	slog.New(slog.NewJSONHandler(&jsonBuf, nil)).Info("guard", "x", x)
	slog.New(slog.NewTextHandler(&textBuf, nil)).Info("guard", "x", x)
	return map[string]string{
		"%v":      fmt.Sprintf("%v", x),
		"%+v":     fmt.Sprintf("%+v", x),
		"%#v":     fmt.Sprintf("%#v", x),
		"%s":      fmt.Sprintf("%s", x),
		"slog":    jsonBuf.String(),
		"slogTxt": textBuf.String(),
	}
}

func fill(v reflect.Value, depth int) {
	if depth > 6 {
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(Sentinel)
	case reflect.Pointer:
		n := reflect.New(v.Type().Elem())
		fill(n.Elem(), depth+1)
		v.Set(n)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fill(s.Index(0), depth+1)
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k := reflect.New(v.Type().Key()).Elem()
		fill(k, depth+1)
		e := reflect.New(v.Type().Elem()).Elem()
		fill(e, depth+1)
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			fill(addressable(v.Field(i)), depth+1)
		}
	case reflect.Interface:
		if v.Type().NumMethod() == 0 {
			v.Set(reflect.ValueOf(Sentinel))
		}
	case reflect.Invalid, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128,
		reflect.Array, reflect.Chan, reflect.Func, reflect.UnsafePointer:
	}
}

func addressable(f reflect.Value) reflect.Value {
	if f.CanSet() {
		return f
	}
	return reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem()
}

func exportedTypeNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	var names []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			return nil, err
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.TYPE {
				continue
			}
			for _, s := range g.Specs {
				if ts := s.(*ast.TypeSpec); ts.Name.IsExported() {
					names = append(names, ts.Name.Name)
				}
			}
		}
	}
	sort.Strings(names)
	return names, nil
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func excerpt(s string) string {
	if len(s) > 240 {
		return s[:240] + "…"
	}
	return s
}
