package goroutineguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func containsRecover(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "recover" {
				found = true
			}
		}
		return !found
	})
	return found
}

func protectedBody(body *ast.BlockStmt, funcs map[string][]*ast.FuncDecl) bool {
	for _, stmt := range body.List {
		d, ok := stmt.(*ast.DeferStmt)
		if !ok {
			continue
		}
		switch fn := d.Call.Fun.(type) {
		case *ast.FuncLit:
			if containsRecover(fn.Body) {
				return true
			}
		case *ast.Ident:
			if anyRecovers(funcs[fn.Name]) {
				return true
			}
		case *ast.SelectorExpr:
			if id, ok := fn.X.(*ast.Ident); ok && id.Name == "gosafe" && fn.Sel.Name == "Recover" {
				return true
			}
			if anyRecovers(funcs[fn.Sel.Name]) {
				return true
			}
		}
	}
	return false
}

func anyRecovers(decls []*ast.FuncDecl) bool {
	for _, decl := range decls {
		if decl.Body != nil && containsRecover(decl.Body) {
			return true
		}
	}
	return false
}

func goroutineProtected(call *ast.CallExpr, funcs map[string][]*ast.FuncDecl) bool {
	switch fn := call.Fun.(type) {
	case *ast.FuncLit:
		return protectedBody(fn.Body, funcs)
	case *ast.Ident:
		return allProtected(funcs[fn.Name], funcs)
	case *ast.SelectorExpr:
		return allProtected(funcs[fn.Sel.Name], funcs)
	}
	return false
}

func allProtected(decls []*ast.FuncDecl, funcs map[string][]*ast.FuncDecl) bool {
	if len(decls) == 0 {
		return false
	}
	for _, decl := range decls {
		if decl.Body == nil || !protectedBody(decl.Body, funcs) {
			return false
		}
	}
	return true
}

func recvName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	t := fn.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

func scanTree(t *testing.T, root string) []string {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "testdata", "node_modules", "dist", ".git":
				if path != root {
					return filepath.SkipDir
				}
			}
			dirs = append(dirs, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, dir := range dirs {
		out = append(out, scanDir(t, root, dir)...)
	}
	sort.Strings(out)
	return out
}

func scanDir(t *testing.T, root, dir string) []string {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	pkgs := make(map[string]map[string]*ast.File)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		pkg := file.Name.Name
		if pkgs[pkg] == nil {
			pkgs[pkg] = make(map[string]*ast.File)
		}
		pkgs[pkg][path] = file
	}
	var out []string
	for _, pkg := range pkgs {
		funcs := map[string][]*ast.FuncDecl{}
		for _, file := range pkg {
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok {
					funcs[fn.Name.Name] = append(funcs[fn.Name.Name], fn)
				}
			}
		}
		for path, file := range pkg {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					g, ok := n.(*ast.GoStmt)
					if !ok {
						return true
					}
					if !goroutineProtected(g.Call, funcs) {
						out = append(out, filepath.ToSlash(rel)+"::"+recvName(fn))
					}
					return true
				})
			}
		}
	}
	return out
}

var goroutineWhitelist = map[string]string{
	"cmd/agents-managerd-go/main.go::serve":                                  "srv.Serve 由 net/http 自行 recover handler panic，本段只轉送錯誤",
	"cmd/agents-managerd-go/wire_ports.go::core.livePreviewLoopback":         "srv.Serve 由 net/http 自行 recover handler panic",
	"cmd/agents-managerd-go/wire_share.go::core.sharePortalListener":         "srv.Serve 由 net/http 自行 recover handler panic，並已 log",
	"internal/agy/rtk.go::RunRtkRewrite":                                     "cmd.Wait 只以 timer 收斂，不解析外部資料",
	"internal/cmd/remotecargo/proc.go::waitProcess":                          "只轉送 p.Wait 結果，由 ticker 與呼叫端收斂",
	"internal/cmd/statusline/relay.go::runUserCommand":                       "只等 cmd.Wait 並送進緩衝通道；外部輸出由同函式已保護的讀取段處理",
	"internal/herdr/relay.go::Relay.drop":                                    "只回收已結束的子行程",
	"internal/herdr/unit.go::StartServer":                                    "只回收子行程",
	"internal/herdrport/probe.go::StartProbeServer":                          "只回收子行程",
	"internal/hostexec/run.go::Port.run":                                     "只等 procExited／cmd.Wait 並送進通道，由 timer 收斂",
	"internal/hostexec/sandbox_linux.go::Port.ExecSandboxed":                 "只等 cmd.Wait 與讀取段收斂；外部輸出由同函式已保護的讀取段處理",
	"internal/hostexec/ssh.go::SSH.StartMaster":                              "只等 master 行程結束並 close 通知",
	"internal/hostexec/stdio.go::stdioProc.Close":                            "只等 cmd.Wait 並以 close 通知",
	"internal/hostexec/stream.go::Stream.Close":                              "只回收子行程並 close 通知",
	"internal/hosts/local.go::RunWithStdin":                                  "只等 cmd.Wait 並以 timer 收斂；stdin 寫入段另由 wrote 通道收",
	"internal/hosts/local.go::ShLocal":                                       "只等 cmd.Wait 並以 timer 收斂",
	"internal/lifecycle/clihooks/codex.go::Codex.LockHome":                   "只做 Mutex Lock／Unlock 與 close 通知，無外部資料",
	"internal/ports/portstest/localfs_conformance.go::RunLocalFSConformance": "測試輔助（portstest），只在 conformance 測試內執行，不在 daemon 常駐路徑",
	"internal/preview/local.go::dialLoopback":                                "只對本機 loopback 撥號並關閉，不解析外部資料",
	"internal/preview/probe.go::loopbackPortListening":                       "只對本機 loopback 撥號探測",
	"internal/preview/proxy.go::Proxy.Serve":                                 "只在 ctx 結束時 srv.Close；srv.Serve 段已另行包好",
	"internal/preview/proxy.go::Proxy.forward":                               "只等 lease 或 base.Done 後 cancel",
	"internal/preview/service.go::Service.listeningWindow":                   "只做本機 port 探測的通道轉送",
	"internal/remotelab/lab.go::Lab.StartSSHD":                               "測試輔助（remotelab），只在整合實驗室執行",
	"internal/runners/cliupdate/start.go::Service.StartChained":              "runGuarded 自帶 defer recover 並寫 log",
	"internal/runners/shellidentity/adapters.go::ProcessFence.Exclusive":     "只轉送 identityfence.Exclusive 結果，釋放由呼叫端負責",
	"internal/runners/surveywatch/watch.go::Watcher.Run":                     "half 自帶 defer recover 並於 Run 重拋，不會靜默吞掉",
	"internal/services/ai/voice/admissions.go::Active.Cache":                 "只等 timer 或 done 並 Stop",
}

func TestEveryDaemonGoroutineIsRecoveredOrWhitelisted(t *testing.T) {
	found := map[string]bool{}
	for _, key := range scanTree(t, filepath.Join("..", "..")) {
		found[key] = true
		if _, ok := goroutineWhitelist[key]; !ok {
			t.Errorf("unprotected goroutine in %s: no deferred recover and not whitelisted", key)
		}
	}
	for key := range goroutineWhitelist {
		if !found[key] {
			t.Errorf("stale whitelist entry %s: no unprotected goroutine there any more", key)
		}
	}
}

func TestABareGoroutineIsReported(t *testing.T) {
	root := t.TempDir()
	src := "package p\n\nfunc start() {\n\tgo work()\n}\n\nfunc work() {}\n"
	if err := os.WriteFile(filepath.Join(root, "p.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	got := scanTree(t, root)
	if len(got) != 1 || got[0] != "p.go::start" {
		t.Fatalf("scan = %v, want the bare goroutine in start", got)
	}
}
