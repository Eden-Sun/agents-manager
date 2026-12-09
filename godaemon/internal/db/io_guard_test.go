package db

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

const godaemonModule = "github.com/Eden-Sun/agents-manager/godaemon"

var ioForbiddenPkgs = map[string]string{
	"net/http":                         "HTTP",
	"net":                              "網路",
	"os/exec":                          "子行程",
	godaemonModule + "/internal/herdr": "herdr RPC",
	godaemonModule + "/internal/deps":  "依賴注入的外部元件",
}

var osWriteFuncs = map[string]bool{
	"Create": true, "WriteFile": true, "OpenFile": true, "Rename": true, "Remove": true,
	"RemoveAll": true, "Mkdir": true, "MkdirAll": true, "Chmod": true, "Chown": true, "Lchown": true,
	"Chtimes": true, "Truncate": true, "Symlink": true, "Link": true,
}

type module struct {
	prefix, dir string
}

type funcSrc struct {
	decl *ast.FuncDecl
	info *types.Info
}

type ioScanner struct {
	fset    *token.FileSet
	mods    []module
	pkgs    map[string]*types.Package
	funcs   map[*types.Func]funcSrc
	loading map[string]bool
	visited map[*types.Func]bool
	found   []string
	seen    map[string]bool
}

var (
	ioStdFset = token.NewFileSet()
	ioStdImp  = importer.ForCompiler(ioStdFset, "source", nil)
	ioStdMu   sync.Mutex
)

func importStd(path string) (*types.Package, error) {
	ioStdMu.Lock()
	defer ioStdMu.Unlock()
	return ioStdImp.Import(path)
}

func newIOScanner(mods []module) *ioScanner {
	return &ioScanner{
		fset:    ioStdFset,
		mods:    mods,
		pkgs:    map[string]*types.Package{},
		funcs:   map[*types.Func]funcSrc{},
		loading: map[string]bool{},
		visited: map[*types.Func]bool{},
		seen:    map[string]bool{},
	}
}

func (s *ioScanner) moduleDir(path string) (string, bool) {
	best, bestLen := "", -1
	dir := ""
	for _, m := range s.mods {
		if path == m.prefix || strings.HasPrefix(path, m.prefix+"/") {
			if len(m.prefix) > bestLen {
				best, bestLen = m.prefix, len(m.prefix)
				dir = filepath.Join(m.dir, strings.TrimPrefix(strings.TrimPrefix(path, m.prefix), "/"))
			}
		}
	}
	return dir, best != ""
}

func (s *ioScanner) Import(path string) (*types.Package, error) {
	if p, ok := s.pkgs[path]; ok {
		return p, nil
	}
	if dir, ok := s.moduleDir(path); ok {
		src, err := s.parseDir(dir, false)
		if err != nil {
			return nil, err
		}
		if src == nil {
			return nil, fmt.Errorf("no Go files for %s", path)
		}
		p, _ := s.check(path, src)
		s.pkgs[path] = p
		return p, nil
	}
	if strings.Contains(strings.SplitN(path, "/", 2)[0], ".") {
		name := filepath.Base(path)
		p := types.NewPackage(path, name)
		p.MarkComplete()
		s.pkgs[path] = p
		return p, nil
	}
	p, err := importStd(path)
	if err == nil {
		s.pkgs[path] = p
	}
	return p, err
}

type pkgFiles struct {
	name  string
	files []*ast.File
}

func (s *ioScanner) parseDir(dir string, withTests bool) ([]pkgFiles, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	byName := map[string]*pkgFiles{}
	var order []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		if !withTests && strings.HasSuffix(name, "_test.go") {
			continue
		}
		if ok, err := build.Default.MatchFile(dir, name); err != nil || !ok {
			continue
		}
		f, err := parser.ParseFile(s.fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			return nil, err
		}
		pf := byName[f.Name.Name]
		if pf == nil {
			pf = &pkgFiles{name: f.Name.Name}
			byName[f.Name.Name] = pf
			order = append(order, f.Name.Name)
		}
		pf.files = append(pf.files, f)
	}
	var out []pkgFiles
	for _, n := range order {
		out = append(out, *byName[n])
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func (s *ioScanner) check(path string, groups []pkgFiles) (*types.Package, []*types.Info) {
	var pkg *types.Package
	var infos []*types.Info
	for _, g := range groups {
		info := &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		}
		conf := types.Config{Importer: s, Error: func(error) {}}
		p, _ := conf.Check(path, s.fset, g.files, info)
		if p != nil && p.Name() == g.name && pkg == nil {
			pkg = p
		}
		for _, f := range g.files {
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok {
					continue
				}
				if fn, ok := info.Defs[fd.Name].(*types.Func); ok {
					s.funcs[fn] = funcSrc{decl: fd, info: info}
				}
			}
		}
		infos = append(infos, info)
	}
	if pkg == nil {
		pkg = types.NewPackage(path, groups[0].name)
	}
	return pkg, infos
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

func (s *ioScanner) report(pos token.Pos, msg string) {
	line := fmt.Sprintf("%s: %s", s.fset.Position(pos), msg)
	if !s.seen[line] {
		s.seen[line] = true
		s.found = append(s.found, line)
	}
}

func (s *ioScanner) scanRoot(groups []pkgFiles, path string) {
	for _, g := range groups {
		info := &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		}
		conf := types.Config{Importer: s, Error: func(error) {}}
		conf.Check(path, s.fset, g.files, info)
		for _, f := range g.files {
			for _, d := range f.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok {
					if fn, ok := info.Defs[fd.Name].(*types.Func); ok {
						s.funcs[fn] = funcSrc{decl: fd, info: info}
					}
				}
			}
		}
		for _, f := range g.files {
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || !isWithWriteTx(call.Fun) || len(call.Args) < 3 {
					return true
				}
				s.scanCallback(call.Args[2], info)
				return true
			})
		}
	}
}

func (s *ioScanner) scanCallback(cb ast.Expr, info *types.Info) {
	switch c := unparen(cb).(type) {
	case *ast.FuncLit:
		s.scanNode(c.Body, info)
	case *ast.Ident, *ast.SelectorExpr:
		fn := calleeOf(c, info)
		if fn == nil {
			s.report(cb.Pos(), "WithWriteTx 的 callback 無法解析（既不是函式字面值，也不是可解析的具名函式），無法檢查 I/O")
			return
		}
		s.followFunc(fn, cb.Pos())
	default:
		s.report(cb.Pos(), "WithWriteTx 的 callback 無法解析，無法檢查 I/O")
	}
}

func (s *ioScanner) scanNode(n ast.Node, info *types.Info) {
	ast.Inspect(n, func(m ast.Node) bool {
		call, ok := m.(*ast.CallExpr)
		if !ok {
			return true
		}
		if tv, ok := info.Types[call.Fun]; ok && tv.IsType() {
			return true
		}
		fn := calleeOf(call.Fun, info)
		if fn != nil {
			s.checkCallee(fn, call.Pos())
		}
		return true
	})
}

func (s *ioScanner) checkCallee(fn *types.Func, at token.Pos) {
	if fn.Pkg() == nil {
		return
	}
	path := fn.Pkg().Path()
	sig := fn.Type().(*types.Signature)
	recv := sig.Recv()
	if why, bad := ioForbiddenPkgs[path]; bad {
		s.report(at, fmt.Sprintf("WithWriteTx 的 callback 內呼叫 %s（%s）", qualifiedName(fn), why))
		return
	}
	if path == "os" {
		if recv == nil && osWriteFuncs[fn.Name()] {
			s.report(at, fmt.Sprintf("WithWriteTx 的 callback 內寫檔（%s）", qualifiedName(fn)))
			return
		}
		if recv != nil && isOSFilePtr(recv.Type()) {
			s.report(at, fmt.Sprintf("WithWriteTx 的 callback 內對檔案做 I/O（%s）", qualifiedName(fn)))
			return
		}
	}
	if _, ok := s.moduleDir(path); ok {
		s.followFunc(fn, at)
	}
}

func (s *ioScanner) followFunc(fn *types.Func, at token.Pos) {
	if s.visited[fn] {
		return
	}
	s.visited[fn] = true
	src, ok := s.funcs[fn]
	if !ok {
		if fn.Pkg() != nil {
			if _, mod := s.moduleDir(fn.Pkg().Path()); mod {
				s.Import(fn.Pkg().Path())
				src, ok = s.funcs[fn]
			}
		}
		if !ok {
			return
		}
	}
	if src.decl.Body != nil {
		s.scanNode(src.decl.Body, src.info)
	}
}

func calleeOf(fun ast.Expr, info *types.Info) *types.Func {
	switch f := unparen(fun).(type) {
	case *ast.Ident:
		fn, _ := info.Uses[f].(*types.Func)
		return fn
	case *ast.SelectorExpr:
		if sel, ok := info.Selections[f]; ok {
			if types.IsInterface(sel.Recv()) {
				return nil
			}
			fn, _ := sel.Obj().(*types.Func)
			return fn
		}
		fn, _ := info.Uses[f.Sel].(*types.Func)
		return fn
	}
	return nil
}

func unparen(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}

func isOSFilePtr(t types.Type) bool {
	p, ok := t.(*types.Pointer)
	if !ok {
		return false
	}
	n, ok := p.Elem().(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "os" && n.Obj().Name() == "File"
}

func qualifiedName(fn *types.Func) string {
	sig := fn.Type().(*types.Signature)
	if recv := sig.Recv(); recv != nil {
		t := recv.Type()
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
		}
		if n, ok := t.(*types.Named); ok {
			return fmt.Sprintf("%s.(%s).%s", fn.Pkg().Path(), n.Obj().Name(), fn.Name())
		}
	}
	return fn.Pkg().Path() + "." + fn.Name()
}

func scanWriteTxIO(mods []module, roots []module) ([]string, error) {
	s := newIOScanner(mods)
	var dirs []string
	for _, r := range roots {
		err := filepath.WalkDir(r.dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				return nil
			}
			if path != r.dir && (d.Name() == "vendor" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			dirs = append(dirs, path)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		if !dirHasWriteTx(dir) {
			continue
		}
		groups, err := s.parseDir(dir, true)
		if err != nil {
			return nil, err
		}
		if len(groups) == 0 {
			continue
		}
		path := importPathOf(mods, dir)
		s.scanRoot(groups, path)
	}
	return s.found, nil
}

func dirHasWriteTx(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err == nil && bytes.Contains(b, []byte("WithWriteTx")) {
			return true
		}
	}
	return false
}

func importPathOf(mods []module, dir string) string {
	best := ""
	bestPath := ""
	for _, m := range mods {
		rel, err := filepath.Rel(m.dir, dir)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		if len(m.dir) > len(best) {
			best = m.dir
			bestPath = m.prefix
			if rel != "." {
				bestPath = m.prefix + "/" + filepath.ToSlash(rel)
			}
		}
	}
	return bestPath
}

func godaemonRoot(t *testing.T) module {
	t.Helper()
	dir, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return module{prefix: godaemonModule, dir: dir}
}

var realTreeScan = sync.OnceValues(func() ([]string, error) {
	dir, err := filepath.Abs("../..")
	if err != nil {
		return nil, err
	}
	root := module{prefix: godaemonModule, dir: dir}
	return scanWriteTxIO([]module{root}, []module{root})
})

func TestWithWriteTxCallbacksDoNoOutsideIO(t *testing.T) {
	t.Parallel()
	findings, err := realTreeScan()
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("WithWriteTx 交易內不得做非 SQLite 的 I/O（改用 afterCommit）：\n%s", strings.Join(findings, "\n"))
	}
}

func TestWriteTxIOScanCatchesEveryPlantedCall(t *testing.T) {
	t.Parallel()
	root := godaemonRoot(t)
	planted := t.TempDir()
	herdrStub := t.TempDir()
	if err := os.WriteFile(filepath.Join(herdrStub, "herdr.go"), []byte(`package herdr

type Client struct{}

func (c *Client) PaneSendText(paneID, text string) error { return nil }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	src := `package planted

import (
	"context"
	"database/sql"
	"net/http"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

type emitter struct{ hc *http.Client }

func (e emitter) Emit(kind string) error {
	_, err := e.hc.Post("http://127.0.0.1/x", "application/json", nil)
	return err
}

type state struct {
	em emitter
	hc *http.Client
	h  *herdr.Client
}

func (s state) helper() error {
	_, err := http.Get("http://x")
	return err
}

func run(ctx context.Context, rw *sql.DB, s state) error {
	return db.WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		_ = s.em.Emit("kind")
		_, _ = s.hc.Get("http://x")
		_ = s.h.PaneSendText("w1:p1", "hi")
		_ = s.helper()
		http.Get("http://x")
		return nil
	}, func(context.Context) error {
		_, err := http.Get("http://after-commit-is-allowed")
		return err
	})
}

func writes() error {
	return os.WriteFile("/tmp/x", nil, 0o600)
}
`
	if err := os.WriteFile(filepath.Join(planted, "planted.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	mods := []module{
		{prefix: "planted", dir: planted},
		{prefix: godaemonModule + "/internal/herdr", dir: herdrStub},
		root,
	}
	findings, err := scanWriteTxIO(mods, []module{{prefix: "planted", dir: planted}})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(findings, "\n")
	for _, want := range []string{
		"net/http.(Client).Get",
		"net/http.(Client).Post",
		"internal/herdr.(Client).PaneSendText",
		"net/http.Get",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("scanner missed %q:\n%s", want, joined)
		}
	}
	if n := len(findings); n != 5 {
		t.Fatalf("findings = %d, want 5 (Emit's http call via method, hc.Get, PaneSendText, helper's http.Get, direct http.Get); after-commit http and the os.WriteFile outside the callback must not count:\n%s", n, joined)
	}
	if strings.Contains(joined, "after-commit-is-allowed") || strings.Contains(joined, "os.WriteFile") {
		t.Fatalf("calls outside the callback were flagged:\n%s", joined)
	}
}

func TestWriteTxIOScanFlagsOSWritesAndUnresolvableCallbacks(t *testing.T) {
	t.Parallel()
	root := godaemonRoot(t)
	planted := t.TempDir()
	src := `package planted

import (
	"context"
	"database/sql"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func run(ctx context.Context, rw *sql.DB, cb func(*sql.Tx) error) error {
	f, _ := os.Create("/tmp/x")
	_ = db.WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		_, _ = f.WriteString("x")
		return os.Remove("/tmp/y")
	})
	return db.WithWriteTx(ctx, rw, cb)
}
`
	if err := os.WriteFile(filepath.Join(planted, "planted.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	mods := []module{{prefix: "planted", dir: planted}, root}
	findings, err := scanWriteTxIO(mods, []module{{prefix: "planted", dir: planted}})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(findings, "\n")
	for _, want := range []string{"對檔案做 I/O", "os.Remove", "無法解析"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("scanner missed %q:\n%s", want, joined)
		}
	}
}

func TestWriteTxIOScanFlagsNetAndExecCalls(t *testing.T) {
	t.Parallel()
	root := godaemonRoot(t)
	planted := t.TempDir()
	src := `package planted

import (
	"context"
	"database/sql"
	"net"
	"os/exec"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func run(ctx context.Context, rw *sql.DB) error {
	return db.WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		_, _ = net.Dial("tcp", "127.0.0.1:1")
		return exec.Command("true").Run()
	})
}
`
	if err := os.WriteFile(filepath.Join(planted, "planted.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	findings, err := scanWriteTxIO([]module{{prefix: "planted", dir: planted}, root}, []module{{prefix: "planted", dir: planted}})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(findings, "\n")
	for _, want := range []string{"net.Dial", "os/exec.Command"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("scanner missed %q:\n%s", want, joined)
		}
	}
}
