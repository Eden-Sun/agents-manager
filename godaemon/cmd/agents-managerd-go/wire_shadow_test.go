package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

func usesByFunc(t *testing.T) (map[string][]string, map[string]int) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	uses := map[string][]string{}
	guarded := map[string]int{}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					uses[id.Name] = append(uses[id.Name], name+":"+fn.Name.Name)
				}
				return true
			})
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				ifs, ok := n.(*ast.IfStmt)
				if !ok {
					return true
				}
				cond, ok := ifs.Cond.(*ast.BinaryExpr)
				if !ok || cond.Op != token.NEQ {
					return true
				}
				star, ok := cond.X.(*ast.StarExpr)
				lit, isLit := cond.Y.(*ast.BasicLit)
				if !ok || !isLit || lit.Value != `""` {
					return true
				}
				if id, ok := star.X.(*ast.Ident); !ok || id.Name != "shadowDB" {
					return true
				}
				ast.Inspect(ifs.Body, func(m ast.Node) bool {
					if id, ok := m.(*ast.Ident); ok {
						guarded[id.Name]++
					}
					return true
				})
				return true
			})
		}
	}
	return uses, guarded
}

func TestShadowEntryPointsAreReachedOnlyThroughBuildCoreInShadowDBMode(t *testing.T) {
	uses, guarded := usesByFunc(t)
	want := map[string]string{
		"newShadowCore":     "wire.go:buildCore",
		"openShadowPool":    "wire.go:newShadowCore",
		"newRuntimeSet":     "wire.go:buildCore",
		"shadowReplayPorts": "wire_ports.go:newRuntimeSet",
		"buildCore":         "main.go:serve",
	}
	for name, only := range want {
		got := uses[name]
		if len(got) != 1 || got[0] != only {
			t.Errorf("%s must be referenced exactly once, from %s; got %v", name, only, got)
		}
	}
	if guarded["buildCore"] != 1 {
		t.Errorf("buildCore must be called only inside `if *shadowDB != \"\"`; guarded references = %d", guarded["buildCore"])
	}
}

func TestShadowPoolAndReplayEnginesHaveDedicatedFactories(t *testing.T) {
	uses, _ := usesByFunc(t)
	for name, factory := range map[string]string{
		"OpenShadowRW":   "wire_shadow.go:openShadowPool",
		"NewReplayHerdr": "wire_ports.go:shadowReplayPorts",
		"NewReplayLLM":   "wire_ports.go:shadowReplayPorts",
	} {
		if got := uses[name]; len(got) != 1 || got[0] != factory {
			t.Errorf("%s must be referenced exactly once, from %s; got %v", name, factory, got)
		}
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var replayImports []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			if strings.HasSuffix(strings.Trim(imp.Path.Value, `"`), "/internal/shadow") {
				replayImports = append(replayImports, name)
			}
		}
	}
	if len(replayImports) != 1 || replayImports[0] != "wire_ports.go" {
		t.Errorf("only wire_ports.go may import internal/shadow, got %v", replayImports)
	}
}
