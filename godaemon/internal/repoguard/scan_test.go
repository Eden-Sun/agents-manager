package repoguard_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type value struct {
	path     string
	complete bool
}

type scope map[string]*value

func scanRepoReads(t *testing.T, godaemon, repo string) (map[repoRef]bool, []string) {
	t.Helper()
	return scanReads(t, godaemon, repo, false)
}

func scanReads(t *testing.T, godaemon, repo string, everyFile bool) (map[repoRef]bool, []string) {
	t.Helper()
	self, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string][]string{}
	err = filepath.WalkDir(godaemon, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") && filepath.Dir(path) != self {
			dirs[filepath.Dir(path)] = append(dirs[filepath.Dir(path)], path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	refs := map[repoRef]bool{}
	var problems []string
	for dir, paths := range dirs {
		files := map[string]*ast.File{}
		for _, path := range paths {
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			files[path] = f
		}
		pkg := packageScope(files)
		for path, f := range files {
			if !everyFile && !strings.HasSuffix(path, "_test.go") {
				continue
			}
			rel, err := filepath.Rel(repo, path)
			if err != nil {
				t.Fatal(err)
			}
			test := filepath.ToSlash(rel)
			if usesCallerLocation(f) {
				problems = append(problems, test+" uses runtime.Caller or Getwd; the scanner cannot follow those paths")
			}
			for _, v := range sinkValues(f, pkg) {
				if why := collect(refs, test, dir, godaemon, repo, v); why != "" {
					problems = append(problems, why)
				}
			}
		}
	}
	return refs, problems
}

func collect(refs map[repoRef]bool, test, dir, godaemon, repo string, v value) string {
	clean := filepath.Clean(v.path)
	if clean != ".." && !strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return ""
	}
	abs := filepath.Join(dir, clean)
	if !within(abs, repo) || within(abs, godaemon) {
		return ""
	}
	source, err := filepath.Rel(repo, abs)
	if err != nil {
		return test + ": " + err.Error()
	}
	source = filepath.ToSlash(source)
	matches := []string{abs}
	if strings.ContainsAny(clean, "*?[") {
		matches, err = filepath.Glob(abs)
		if err != nil {
			return test + ": bad pattern " + source
		}
	}
	for _, m := range matches {
		if within(godaemon, m) {
			return test + " reads under the repo root through a path the scanner cannot resolve; use literal path segments"
		}
		err := filepath.WalkDir(m, func(path string, d fs.DirEntry, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil || d.IsDir() || within(path, godaemon) {
				return err
			}
			r, err := filepath.Rel(repo, path)
			if err != nil {
				return err
			}
			refs[repoRef{test: test, file: filepath.ToSlash(r), source: source}] = true
			return nil
		})
		if err != nil {
			return test + ": " + err.Error()
		}
	}
	return ""
}

func usesCallerLocation(f *ast.File) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			switch selectorName(sel) {
			case "runtime.Caller", "os.Getwd", "syscall.Getwd":
				found = true
			}
		}
		return !found
	})
	return found
}

func selectorName(e ast.Expr) string {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return pkg.Name + "." + sel.Sel.Name
}

func packageScope(files map[string]*ast.File) scope {
	pkg := scope{}
	for range 3 {
		for _, f := range files {
			for _, decl := range f.Decls {
				g, ok := decl.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, spec := range g.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok || len(vs.Names) != len(vs.Values) {
						continue
					}
					for i, name := range vs.Names {
						if v, ok := eval(vs.Values[i], pkg); ok {
							pkg[name.Name] = &v
						}
					}
				}
			}
		}
	}
	return pkg
}

func localScope(fn ast.Node, pkg scope) scope {
	env := scope{}
	for k, v := range pkg {
		env[k] = v
	}
	assigned := map[string]int{}
	define := func(lhs []ast.Expr, rhs []ast.Expr) {
		for i, l := range lhs {
			id, ok := l.(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			assigned[id.Name]++
			env[id.Name] = nil
			if assigned[id.Name] == 1 && len(lhs) == len(rhs) {
				if v, ok := eval(rhs[i], env); ok {
					env[id.Name] = &v
				}
			}
		}
	}
	ast.Inspect(fn, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			define(x.Lhs, x.Rhs)
		case *ast.ValueSpec:
			names := make([]ast.Expr, len(x.Names))
			for i, name := range x.Names {
				names[i] = name
			}
			define(names, x.Values)
		case *ast.RangeStmt:
			define([]ast.Expr{x.Key, x.Value}, nil)
		case *ast.Field:
			for _, name := range x.Names {
				env[name.Name] = nil
			}
		}
		return true
	})
	return env
}

func sinkValues(f *ast.File, pkg scope) []value {
	var out []value
	for _, decl := range f.Decls {
		env := localScope(decl, pkg)
		sink := func(exprs ...ast.Expr) {
			for _, e := range exprs {
				if v, ok := eval(e, env); ok {
					out = append(out, v)
				}
			}
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if !isPathBuilder(x) {
					sink(x.Args...)
				}
			case *ast.CompositeLit:
				sink(x.Elts...)
			case *ast.KeyValueExpr:
				sink(x.Key, x.Value)
			case *ast.ReturnStmt:
				sink(x.Results...)
			case *ast.AssignStmt:
				for i, l := range x.Lhs {
					id, plain := l.(*ast.Ident)
					if len(x.Lhs) == len(x.Rhs) && (!plain || env[id.Name] == nil) {
						sink(x.Rhs[i])
					}
				}
			}
			return true
		})
	}
	return out
}

func isPathBuilder(call *ast.CallExpr) bool {
	switch selectorName(call.Fun) {
	case "filepath.Join", "path.Join", "fmt.Sprintf", "filepath.Clean", "filepath.FromSlash", "filepath.ToSlash":
		return true
	}
	return false
}

func eval(e ast.Expr, env scope) (value, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return value{}, false
		}
		s, err := strconv.Unquote(x.Value)
		return value{s, true}, err == nil
	case *ast.Ident:
		if v := env[x.Name]; v != nil {
			return *v, true
		}
	case *ast.ParenExpr:
		return eval(x.X, env)
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return value{}, false
		}
		left, ok := eval(x.X, env)
		if !ok || !left.complete {
			return left, ok
		}
		right, ok := eval(x.Y, env)
		if !ok {
			return value{directoryPrefix(left.path), false}, true
		}
		return value{left.path + right.path, right.complete}, true
	case *ast.CallExpr:
		return evalCall(x, env)
	}
	return value{}, false
}

func evalCall(call *ast.CallExpr, env scope) (value, bool) {
	if !isPathBuilder(call) || len(call.Args) == 0 {
		return value{}, false
	}
	name := selectorName(call.Fun)
	var args []string
	complete := true
	for _, a := range call.Args {
		v, ok := eval(a, env)
		if ok {
			args = append(args, v.path)
		}
		if !ok || !v.complete {
			complete = false
			break
		}
	}
	if len(args) == 0 {
		return value{}, false
	}
	switch name {
	case "filepath.Join", "path.Join":
		return value{filepath.Join(args...), complete}, true
	case "fmt.Sprintf":
		if complete {
			rest := make([]any, len(args)-1)
			for i, a := range args[1:] {
				rest[i] = a
			}
			return value{fmt.Sprintf(args[0], rest...), true}, true
		}
		prefix, _, _ := strings.Cut(args[0], "%")
		return value{directoryPrefix(prefix), false}, true
	}
	return value{args[0], complete}, true
}

func directoryPrefix(s string) string {
	return s[:strings.LastIndex(s, "/")+1]
}
