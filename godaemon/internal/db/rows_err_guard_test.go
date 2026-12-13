package db

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func rowsVar(as *ast.AssignStmt) (*ast.Ident, bool) {
	if len(as.Rhs) != 1 || len(as.Lhs) == 0 {
		return nil, false
	}
	call, ok := as.Rhs[0].(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "QueryContext" && sel.Sel.Name != "Query") {
		return nil, false
	}
	id, ok := as.Lhs[0].(*ast.Ident)
	if !ok || id.Name == "_" {
		return nil, false
	}
	return id, true
}

func methodCalledOn(body ast.Node, name, method string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == method {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == name {
				found = true
			}
		}
		return !found
	})
	return found
}

func rowsWithoutErr(fset *token.FileSet, file *ast.File) []string {
	var out []string
	check := func(body *ast.BlockStmt) {
		ast.Inspect(body, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			as, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			id, ok := rowsVar(as)
			if !ok {
				return true
			}
			if methodCalledOn(body, id.Name, "Next") && !methodCalledOn(body, id.Name, "Err") {
				out = append(out, fset.Position(as.Pos()).String())
			}
			return true
		})
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch fn := n.(type) {
		case *ast.FuncDecl:
			if fn.Body != nil {
				check(fn.Body)
			}
		case *ast.FuncLit:
			check(fn.Body)
		}
		return true
	})
	return out
}

func TestRowsLoopsCheckErr(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "testdata" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		bad = append(bad, rowsWithoutErr(fset, file)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Fatalf("這些查詢走過 rows.Next() 卻沒看 rows.Err()：Next 因錯誤（例如 context 取消、SQLITE_BUSY）回 false 時會被當成「沒有資料」，rows.Close() 也不會回這個錯誤。請在讀完後檢查 rows.Err()：\n%s", strings.Join(bad, "\n"))
	}
}

func TestRowsGuardFlagsAMissingErrCheck(t *testing.T) {
	const src = `package x
func a(q Q) error {
	rows, err := q.QueryContext(ctx, "SELECT 1")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
	}
	return nil
}
func b(q Q) error {
	rows, err := q.QueryContext(ctx, "SELECT 1")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}
func c(q Q) error {
	rows, err := q.QueryContext(ctx, "SELECT 1")
	if err != nil {
		return err
	}
	return scan(rows)
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := rowsWithoutErr(fset, file)
	if len(got) != 1 || !strings.HasPrefix(got[0], "x.go:3:") {
		t.Fatalf("want only a() flagged, got %v", got)
	}
}
