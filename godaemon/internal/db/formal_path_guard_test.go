package db_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var rawSQLAllowedDirs = []string{"internal/db", "internal/testdb", "internal/schemaguard"}

func violations(file string, src []byte, rawSQLAllowed bool) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		return nil, err
	}
	at := func(pos token.Pos, what string) string {
		return fset.Position(pos).String() + ": " + what
	}
	sqlNames := map[string]bool{}
	var out []string
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != "database/sql" {
			continue
		}
		name := "sql"
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch name {
		case "_":
		case ".":
			if !rawSQLAllowed {
				out = append(out, at(imp.Pos(), "dot-imports database/sql, so Open and OpenDB cannot be checked"))
			}
		default:
			sqlNames[name] = true
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Recv == nil && x.Name.Name == "OpenShadowRW" {
				return false
			}
		case *ast.Ident:
			if x.Name == "OpenShadowRW" {
				out = append(out, at(x.Pos(), "refers to OpenShadowRW (the shadow pool is for tests and CoreStore only)"))
			}
		case *ast.SelectorExpr:
			id, ok := x.X.(*ast.Ident)
			if ok && sqlNames[id.Name] && !rawSQLAllowed && (x.Sel.Name == "Open" || x.Sel.Name == "OpenDB") {
				out = append(out, at(x.Pos(), "refers to "+id.Name+"."+x.Sel.Name+" (open SQLite through db.Open, db.OpenRW or db.SharedRW)"))
			}
		}
		return true
	})
	return out, nil
}

func underAny(dir string, dirs []string) bool {
	for _, d := range dirs {
		if dir == d || strings.HasPrefix(dir, d+"/") {
			return true
		}
	}
	return false
}

func scanModule(t *testing.T) (found []string, scanned int) {
	t.Helper()
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "vendor" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		vs, err := violations(rel, src, underAny(filepath.ToSlash(filepath.Dir(rel)), rawSQLAllowedDirs))
		if err != nil {
			return err
		}
		scanned++
		found = append(found, vs...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found, scanned
}

func TestFormalCodeReferencesNeitherTheShadowPoolNorARawSQLHandle(t *testing.T) {
	found, scanned := scanModule(t)
	if scanned < 100 {
		t.Fatalf("scanned %d files; the module root is wrong", scanned)
	}
	for _, v := range found {
		t.Error(v)
	}
}

func TestTheGuardCatchesEveryAliasAndReferenceForm(t *testing.T) {
	cases := []struct {
		name          string
		src           string
		rawSQLAllowed bool
		want          int
	}{
		{"direct call", `package p; func f() { db.OpenShadowRW("a", "b") }`, false, 1},
		{"value reference", `package p; func f() { g := db.OpenShadowRW; _ = g }`, false, 1},
		{"unqualified call inside db", `package db; func f() { OpenShadowRW("a", "b") }`, true, 1},
		{"aliased Open call", `package p; import dbsql "database/sql"; func f() { dbsql.Open("sqlite", "x") }`, false, 1},
		{"aliased OpenDB call", `package p; import dbsql "database/sql"; func f() { dbsql.OpenDB(c) }`, false, 1},
		{"aliased Open as a value", `package p; import dbsql "database/sql"; func f() { g := dbsql.Open; _ = g }`, false, 1},
		{"default name Open", `package p; import "database/sql"; func f() { sql.Open("sqlite", "x") }`, false, 1},
		{"dot import", `package p; import . "database/sql"; func f() {}`, false, 1},
		{"raw handle inside a guarded package", `package db; import "database/sql"; func f() { sql.Open("sqlite", "x") }`, true, 0},
		{"shadow declaration itself", `package db; func OpenShadowRW(a, b string) {}`, true, 0},
		{"OpenRW and read-only Open", `package p; func f() { db.OpenRW("d"); db.Open("d") }`, false, 0},
		{"sql name without the import", `package p; func f() { sql.Open("sqlite", "x") }`, false, 0},
	}
	for _, c := range cases {
		vs, err := violations("planted.go", []byte(c.src), c.rawSQLAllowed)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(vs) != c.want {
			t.Errorf("%s: %d findings %v, want %d", c.name, len(vs), vs, c.want)
		}
	}
}

func TestFormalWritePoolRefusesEveryForbiddenTable(t *testing.T) {
	dir, _ := testdb.Fresh(t, "")
	rw, err := db.OpenRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	for _, table := range []string{"runs", "turns", "messages", "bots", "projects", "conversations", "relay_requests"} {
		_, err := rw.Exec("DELETE FROM " + table)
		if err == nil || !strings.Contains(err.Error(), "not authorized") {
			t.Errorf("DELETE FROM %s through OpenRW: err=%v, want not authorized", table, err)
		}
	}
}
