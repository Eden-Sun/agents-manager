package db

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

var ioImportPaths = map[string]string{
	"net/http": "net/http",
	"os/exec":  "os/exec",
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr": "internal/herdr",
}

var osWriteFuncs = map[string]bool{
	"Create": true, "WriteFile": true, "OpenFile": true, "Rename": true, "Remove": true,
	"RemoveAll": true, "Mkdir": true, "MkdirAll": true, "Chmod": true, "Chown": true,
	"Chtimes": true, "Truncate": true, "Symlink": true, "Link": true,
}

func findWriteTxIO(root string) ([]string, error) {
	fset := token.NewFileSet()
	var findings []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		findings = append(findings, scanFileWriteTx(fset, path, file)...)
		return nil
	})
	return findings, err
}

func scanFileWriteTx(fset *token.FileSet, path string, file *ast.File) []string {
	local := map[string]string{}
	for _, imp := range file.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := p[strings.LastIndex(p, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		local[name] = p
	}
	var out []string
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !isWithWriteTx(call.Fun) {
			return true
		}
		where := fset.Position(call.Pos()).String()
		if len(call.Args) < 3 {
			return true
		}
		lit, ok := call.Args[2].(*ast.FuncLit)
		if !ok {
			out = append(out, where+": WithWriteTx 的 callback 不是函式字面值，無法檢查 I/O")
			return true
		}
		ast.Inspect(lit.Body, func(m ast.Node) bool {
			c, ok := m.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := c.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			pkg, ok := local[ident.Name]
			if !ok {
				return true
			}
			if pkg == "os" && osWriteFuncs[sel.Sel.Name] {
				out = append(out, fmt.Sprintf("%s: WithWriteTx 的 callback 內寫檔（os.%s）", fset.Position(c.Pos()), sel.Sel.Name))
			} else if _, bad := ioImportPaths[pkg]; bad {
				out = append(out, fmt.Sprintf("%s: WithWriteTx 的 callback 內做 I/O（%s.%s）", fset.Position(c.Pos()), pkg, sel.Sel.Name))
			}
			return true
		})
		return true
	})
	return out
}

func isWithWriteTx(fun ast.Expr) bool {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name == "WithWriteTx"
	case *ast.SelectorExpr:
		return f.Sel.Name == "WithWriteTx"
	}
	return false
}

func TestWithWriteTxCallbacksDoNoOutsideIO(t *testing.T) {
	findings, err := findWriteTxIO("../..")
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("WithWriteTx 交易內不得做非 SQLite 的 I/O（改用 afterCommit）：\n%s", strings.Join(findings, "\n"))
	}
}

func TestWriteTxIOScanFlagsEveryForbiddenKindOfCall(t *testing.T) {
	dir := t.TempDir()
	src := `package bad

import (
	"net/http"
	"os"
	"os/exec"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func f(ctx context.Context, rw *sql.DB) {
	WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		http.Get("http://x")
		exec.Command("ls").Run()
		os.WriteFile("/tmp/x", nil, 0o600)
		_ = herdr.NewClient("s")
		return nil
	})
	WithWriteTx(ctx, rw, fnValue)
	WithWriteTx(ctx, rw, func(tx *sql.Tx) error { return nil }, func(context.Context) error {
		return http.ErrAbortHandler
	})
}
`
	if err := os.WriteFile(filepath.Join(dir, "bad.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	findings, err := findWriteTxIO(dir)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(findings, "\n")
	for _, want := range []string{"http.Get", "exec.Command", "os.WriteFile", "herdr.NewClient", "函式字面值"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("scanner missed %q:\n%s", want, joined)
		}
	}
	if n := len(findings); n != 5 {
		t.Fatalf("findings = %d, want 5 (http, exec, os, herdr, non-literal); the after-commit http call must not count:\n%s", n, joined)
	}
}
