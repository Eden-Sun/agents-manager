package goroutineguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func guarded(lit *ast.FuncLit) bool {
	for _, stmt := range lit.Body.List {
		d, ok := stmt.(*ast.DeferStmt)
		if !ok {
			continue
		}
		fn, ok := d.Call.Fun.(*ast.FuncLit)
		if !ok {
			continue
		}
		found := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "recover" && len(call.Args) == 0 {
					found = true
				}
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

func scan(src string) ([]bool, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "input.go", src, 0)
	if err != nil {
		return nil, err
	}
	var result []bool
	ast.Inspect(f, func(n ast.Node) bool {
		if g, ok := n.(*ast.GoStmt); ok {
			lit, ok := g.Call.Fun.(*ast.FuncLit)
			result = append(result, ok && guarded(lit))
		}
		return true
	})
	return result, nil
}

func TestScannerFindsDeferredRecoverOnEachGoroutine(t *testing.T) {
	cases := []struct {
		source string
		want   []bool
	}{
		{"package p; func f(){ go func(){ defer func(){ _ = recover() }(); work() }() }", []bool{true}},
		{"package p; func f(){ go func(){ work() }() }", []bool{false}},
		{"package p; func f(){ go func(){ func(){ _ = recover() }() }() }", []bool{false}},
		{"package p; func f(){ go func(){ defer func(){ go func(){ _ = recover() }() }(); work() }() }", []bool{false, false}},
		{"package p; func f(){ go work() }", []bool{false}},
	}
	for _, tc := range cases {
		got, err := scan(tc.source)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(tc.want) {
			t.Fatalf("%q: got %v, want %v", tc.source, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("%q: got %v, want %v", tc.source, got, tc.want)
			}
		}
	}
}

func TestUpdateChainDriveKeepsItsPanicBoundary(t *testing.T) {
	path := filepath.Join("..", "runners", "updatechain", "service.go")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, data, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "spawnDrive" {
			continue
		}
		var count int
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			g, ok := n.(*ast.GoStmt)
			if !ok {
				return true
			}
			count++
			lit, ok := g.Call.Fun.(*ast.FuncLit)
			if !ok || !guarded(lit) {
				t.Errorf("%s: spawnDrive goroutine has no deferred recover", path)
			}
			return true
		})
		if count != 1 {
			t.Errorf("%s: spawnDrive has %d goroutines, want 1", path, count)
		}
		return
	}
	t.Fatal(strings.TrimSpace(path), "has no spawnDrive")
}
