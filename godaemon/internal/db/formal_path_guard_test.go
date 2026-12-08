package db_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type callSite struct {
	file string
	name string
}

func callees(file string, src []byte) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), file, src, 0)
	if err != nil {
		return nil, err
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := c.Fun.(type) {
		case *ast.Ident:
			out = append(out, fn.Name)
		case *ast.SelectorExpr:
			if x, ok := fn.X.(*ast.Ident); ok {
				out = append(out, x.Name+"."+fn.Sel.Name)
			} else {
				out = append(out, fn.Sel.Name)
			}
		}
		return true
	})
	return out, nil
}

func isShadowOpen(name string) bool {
	return name == "OpenShadowRW" || strings.HasSuffix(name, ".OpenShadowRW")
}

func isRawSQLOpen(name string) bool {
	return name == "sql.Open"
}

var rawOpenAllowedDirs = []string{"internal/db", "internal/testdb", "internal/schemaguard"}

func moduleCallSites(t *testing.T, root string, skipDir func(rel string) bool) (sites []callSite, scanned int) {
	t.Helper()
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
		if skipDir != nil && skipDir(filepath.ToSlash(filepath.Dir(rel))) {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		names, err := callees(rel, src)
		if err != nil {
			return err
		}
		scanned++
		for _, n := range names {
			sites = append(sites, callSite{file: filepath.ToSlash(rel), name: n})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sites, scanned
}

func underAny(rel string, dirs []string) bool {
	for _, d := range dirs {
		if rel == d || strings.HasPrefix(rel, d+"/") {
			return true
		}
	}
	return false
}

func TestNoFormalCodeCallsOpenShadowRW(t *testing.T) {
	sites, scanned := moduleCallSites(t, filepath.Join("..", ".."), nil)
	if scanned < 100 {
		t.Fatalf("scanned %d files; the module root is wrong", scanned)
	}
	for _, s := range sites {
		if isShadowOpen(s.name) {
			t.Errorf("%s calls %s: the shadow pool is for tests and CoreStore only", s.file, s.name)
		}
	}
}

func TestRawSQLOpenStaysInsideTheGuardedPackages(t *testing.T) {
	sites, _ := moduleCallSites(t, filepath.Join("..", ".."), func(rel string) bool {
		return underAny(rel, rawOpenAllowedDirs)
	})
	for _, s := range sites {
		if isRawSQLOpen(s.name) {
			t.Errorf("%s calls sql.Open directly: open SQLite through db.Open, db.OpenRW or db.SharedRW", s.file)
		}
	}
}

func TestTheGuardScansCatchEveryPlantedCall(t *testing.T) {
	src := []byte(`package p
import "database/sql"
func f() {
	OpenShadowRW("a", "b")
	db.OpenShadowRW("a", "b")
	alias.OpenShadowRW("a", "b")
	sql.Open("sqlite", "x")
	db.OpenRW("d")
}
`)
	names, err := callees("planted.go", src)
	if err != nil {
		t.Fatal(err)
	}
	var shadow, raw int
	for _, n := range names {
		if isShadowOpen(n) {
			shadow++
		}
		if isRawSQLOpen(n) {
			raw++
		}
	}
	if shadow != 3 || raw != 1 {
		t.Fatalf("shadow=%d raw=%d from %v, want 3 and 1", shadow, raw, names)
	}
	if isShadowOpen("db.OpenRW") || isRawSQLOpen("db.Open") {
		t.Fatal("the guard must not flag OpenRW or the read-only db.Open")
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
