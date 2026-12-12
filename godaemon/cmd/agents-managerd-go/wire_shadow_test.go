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
				if star, ok := ifs.Cond.(*ast.StarExpr); ok {
					if id, ok := star.X.(*ast.Ident); ok && id.Name == "live" {
						ast.Inspect(ifs.Body, func(m ast.Node) bool {
							if id, ok := m.(*ast.Ident); ok {
								guarded["live."+id.Name]++
							}
							return true
						})
					}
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
		"openShadowPool":    "wire.go:newShadowCore",
		"newShadowCore":     "wire.go:buildCore",
		"newRuntimeSet":     "wire.go:buildCore",
		"shadowReplayPorts": "wire_ports.go:newRuntimeSet",
		"newLiveCore":       "wire.go:buildCore",
	}
	for name, only := range want {
		got := uses[name]
		if len(got) != 1 || got[0] != only {
			t.Errorf("%s must be referenced exactly once, from %s; got %v", name, only, got)
		}
	}
	if got := uses["buildCore"]; len(got) != 2 || got[0] != "main.go:serve" || got[1] != "main.go:serve" || guarded["live.buildCore"] != 1 {
		t.Errorf("expected one live and one shadow call in serve, got %v", got)
	}
	if guarded["buildCore"] != 1 {
		t.Errorf("buildCore must be called only inside `if *shadowDB != \"\"`; guarded references = %d", guarded["buildCore"])
	}
}

func TestOnlyWireShadowTouchesTheShadowPoolAndReplayEngine(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	seen := false
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		isRoot := name == "wire_shadow.go"
		seen = seen || isRoot
		for _, imp := range f.Imports {
			if strings.HasSuffix(strings.Trim(imp.Path.Value, `"`), "/internal/shadow") && !isRoot {
				t.Errorf("%s imports internal/shadow; only wire_shadow.go may", name)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "OpenShadowRW" && !isRoot {
				t.Errorf("%s refers to OpenShadowRW; only wire_shadow.go may", name)
			}
			return true
		})
	}
	if !seen {
		t.Fatal("wire_shadow.go is missing")
	}
}

func TestShadowPoolAndReplayEnginesHaveDedicatedFactories(t *testing.T) {
	uses, _ := usesByFunc(t)
	for name, factory := range map[string]string{
		"OpenShadowRW":   "wire_shadow.go:openShadowPool",
		"NewReplayHerdr": "wire_shadow.go:shadowReplayPorts",
		"NewReplayLLM":   "wire_shadow.go:shadowReplayPorts",
	} {
		if got := uses[name]; len(got) != 1 || got[0] != factory {
			t.Errorf("%s must be referenced exactly once, from %s; got %v", name, factory, got)
		}
	}
}
