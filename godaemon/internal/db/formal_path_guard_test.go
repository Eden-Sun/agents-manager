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

var (
	rawSQLAllowedDirs   = []string{"internal/db", "internal/testdb", "internal/schemaguard", "internal/shadow"}
	shadowPoolAllowed   = []string{"internal/shadow", "internal/testdb"}
	shadowImportAllowed = []string{"internal/shadow", "cmd/shadow-replay"}
	testdbImportAllowed = []string{"internal/testdb"}
)

const (
	shadowPkgImport = "github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
	testdbPkgImport = "github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func violations(file string, src []byte, rawSQLAllowed, shadowAllowed, shadowImportOK, testdbImportOK bool) ([]string, error) {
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
		if err != nil {
			continue
		}
		if !shadowImportOK && (path == shadowPkgImport || strings.HasPrefix(path, shadowPkgImport+"/")) {
			out = append(out, at(imp.Pos(), "imports internal/shadow (formal code must never link the shadow replay engine)"))
			continue
		}
		if !testdbImportOK && (path == testdbPkgImport || strings.HasPrefix(path, testdbPkgImport+"/")) {
			out = append(out, at(imp.Pos(), "imports internal/testdb (test fixtures may only be linked from _test.go files)"))
			continue
		}
		if path != "database/sql" {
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
			if x.Recv == nil && (x.Name.Name == "OpenShadowRW" || x.Name.Name == "SetNowFunc") {
				return false
			}
		case *ast.Ident:
			if x.Name == "OpenShadowRW" && !shadowAllowed {
				out = append(out, at(x.Pos(), "refers to OpenShadowRW (the shadow pool is for tests, CoreStore, internal/testdb and internal/shadow only)"))
			}
			if x.Name == "SetNowFunc" && !shadowAllowed {
				out = append(out, at(x.Pos(), "refers to SetNowFunc (global clock override is for tests and internal/shadow only)"))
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
		dir := filepath.ToSlash(filepath.Dir(rel))
		vs, err := violations(rel, src, underAny(dir, rawSQLAllowedDirs), underAny(dir, shadowPoolAllowed), underAny(dir, shadowImportAllowed), underAny(dir, testdbImportAllowed))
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
	t.Parallel()
	found, scanned := scanModule(t)
	if scanned < 100 {
		t.Fatalf("scanned %d files; the module root is wrong", scanned)
	}
	for _, v := range found {
		t.Error(v)
	}
}

func TestTheGuardCatchesEveryAliasAndReferenceForm(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		src            string
		rawSQLAllowed  bool
		shadowAllowed  bool
		shadowImportOK bool
		testdbImportOK bool
		want           int
	}{
		{"direct call", `package p; func f() { db.OpenShadowRW("a", "b") }`, false, false, false, false, 1},
		{"value reference", `package p; func f() { g := db.OpenShadowRW; _ = g }`, false, false, false, false, 1},
		{"unqualified call inside db", `package db; func f() { OpenShadowRW("a", "b") }`, true, false, false, false, 1},
		{"aliased Open call", `package p; import dbsql "database/sql"; func f() { dbsql.Open("sqlite", "x") }`, false, false, false, false, 1},
		{"aliased OpenDB call", `package p; import dbsql "database/sql"; func f() { dbsql.OpenDB(c) }`, false, false, false, false, 1},
		{"aliased Open as a value", `package p; import dbsql "database/sql"; func f() { g := dbsql.Open; _ = g }`, false, false, false, false, 1},
		{"default name Open", `package p; import "database/sql"; func f() { sql.Open("sqlite", "x") }`, false, false, false, false, 1},
		{"dot import", `package p; import . "database/sql"; func f() {}`, false, false, false, false, 1},
		{"raw handle inside a guarded package", `package db; import "database/sql"; func f() { sql.Open("sqlite", "x") }`, true, false, false, false, 0},
		{"shadow declaration itself", `package db; func OpenShadowRW(a, b string) {}`, true, false, false, false, 0},
		{"OpenRW and read-only Open", `package p; func f() { db.OpenRW("d"); db.Open("d") }`, false, false, false, false, 0},
		{"sql name without the import", `package p; func f() { sql.Open("sqlite", "x") }`, false, false, false, false, 0},
		{"formal code imports internal/shadow", `package p; import "` + shadowPkgImport + `"`, false, false, false, false, 1},
		{"shadow replay cmd may import internal/shadow", `package main; import "` + shadowPkgImport + `"`, false, false, true, false, 0},
		{"internal/shadow may call OpenShadowRW", `package shadow; func f() { db.OpenShadowRW("a", "b") }`, true, true, true, false, 0},
		{"formal code calls SetNowFunc", `package p; func f() { db.SetNowFunc(nil) }`, false, false, false, false, 1},
		{"internal/shadow may call SetNowFunc", `package shadow; func f() { db.SetNowFunc(nil) }`, true, true, true, false, 0},
		{"non-test code imports internal/testdb", `package p; import "` + testdbPkgImport + `"`, false, false, false, false, 1},
		{"non-test code imports a testdb subpackage", `package p; import "` + testdbPkgImport + `/extra"`, false, false, false, false, 1},
		{"internal/testdb may be linked from its own directory", `package p; import "` + testdbPkgImport + `"`, false, false, false, true, 0},
	}
	for _, c := range cases {
		vs, err := violations("planted.go", []byte(c.src), c.rawSQLAllowed, c.shadowAllowed, c.shadowImportOK, c.testdbImportOK)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(vs) != c.want {
			t.Errorf("%s: %d findings %v, want %d", c.name, len(vs), vs, c.want)
		}
	}
}

func TestFormalWritePoolRefusesEveryForbiddenTable(t *testing.T) {
	t.Parallel()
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
