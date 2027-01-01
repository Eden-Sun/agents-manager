package repoguard_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const uncachedRel = "scripts/go-uncached.txt"

var reviewedUnresolved = map[string]bool{
	"cmd/agents-managerd-go/wire_runners_quota.go": true,
	"internal/api/aiapi/review.go":                 true,
	"internal/api/aiapi/triage.go":                 true,
	"internal/runners/reconcile/childretire.go":    true,
}

var reviewedStarts = map[string]int{
	"cmd/agents-managerd-go":              78,
	"contract":                            17,
	"internal/agycopy":                    16,
	"internal/api/misc":                   2,
	"internal/api/projgit":                75,
	"internal/apibot/tools":               16,
	"internal/appstate":                   1,
	"internal/bottrash":                   3,
	"internal/calltalk":                   1,
	"internal/cmd/hook":                   9,
	"internal/cmd/statusline":             5,
	"internal/codexhook":                  7,
	"internal/config":                     5,
	"internal/deploywhatsnew":             32,
	"internal/github":                     4,
	"internal/herdr":                      8,
	"internal/herdrport":                  1,
	"internal/hostexec":                   17,
	"internal/hosts":                      5,
	"internal/hosts/hostloops":            5,
	"internal/hosts/mgr":                  4,
	"internal/idalias":                    1,
	"internal/killguard":                  19,
	"internal/lifecycle/agytty":           2,
	"internal/lifecycle/clihooks":         25,
	"internal/lifecycle/hookproc":         1,
	"internal/lifecycle/hookrecv":         1,
	"internal/lifecycle/remoterollout":    14,
	"internal/lifecycle/setup":            49,
	"internal/lifecycle/spoolreplay":      2,
	"internal/lifecycle/start":            19,
	"internal/lifecycle/stop":             1,
	"internal/lifecycle/transcript":       4,
	"internal/localfs":                    31,
	"internal/meeting/intro":              1,
	"internal/meeting/joiner":             15,
	"internal/memproc":                    13,
	"internal/muse":                       6,
	"internal/outbox/remote":              74,
	"internal/quotaagy":                   5,
	"internal/runners/agyinstall":         16,
	"internal/runners/cliupdate":          2,
	"internal/runners/identitysync":       18,
	"internal/runners/paneidentity":       2,
	"internal/runners/quota":              5,
	"internal/runners/remotetrash":        1,
	"internal/runners/shellidentity":      12,
	"internal/runners/shimrefresh":        1,
	"internal/services/ai/consolebalance": 1,
	"internal/share/admin":                2,
	"internal/share/portal":               1,
	"internal/shellstream":                39,
	"internal/tools":                      18,
	"internal/transcriptread":             1,
	"internal/transcriptstage":            1,
	"internal/trust":                      1,
	"internal/voicecall":                  9,
	"internal/winenv":                     1,
	"internal/ws":                         14,
}

func TestEveryInputTheGoTestCacheCannotSeeIsListed(t *testing.T) {
	godaemon, repo := absDir(t, godaemonRel), absDir(t, repoRel)
	listed := loadUncached(t, filepath.Join(repo, uncachedRel), godaemon)
	if problems := uncachedProblems(t, godaemon, repo, listed, reviewedUnresolved, reviewedStarts); len(problems) > 0 {
		t.Fatalf("Go would keep a cached result across changes to these; review, then list in %s or in this test:\n%s", uncachedRel, strings.Join(problems, "\n"))
	}
}

func TestUncachedGuard(t *testing.T) {
	const head = "import (\n\t\"os\"\n\t\"os/exec\"\n\t\"path/filepath\"\n)\n"
	cases := map[string]map[string]string{
		"root kept in a variable": {
			"godaemon/internal/p/p_test.go": "package p\n" + head + "func f() {\n\troot := filepath.Join(\"..\", \"..\", \"..\")\n\tos.ReadFile(filepath.Join(root, \"scripts\", \"agm.py\"))\n}\n",
		},
		"literal in a non-test file": {
			"godaemon/internal/p/p.go":      "package p\n" + head + "func F() { os.ReadFile(\"../../../scripts/agm.py\") }\n",
			"godaemon/internal/p/p_test.go": "package p\nfunc f() { F() }\n",
		},
		"shell reads outside": {
			"godaemon/internal/p/p_test.go": "package p\n" + head + "func f() { exec.Command(\"sh\", \"-c\", \"grep -c X ../../../scripts/agm.py\") }\n",
		},
		"shell reads testdata": {
			"godaemon/internal/p/p_test.go": "package p\n" + head + "func f() { exec.Command(\"sh\", \"-c\", \"test $(cat testdata/b) = good\") }\n",
		},
		"helper of this repo": {
			"godaemon/internal/h/h.go":      "package h\n" + head + "func Run(s string) { run(s) }\nfunc run(s string) { exec.Command(\"sh\", \"-c\", s) }\n",
			"godaemon/internal/p/p_test.go": "package p\nimport \"example.com/m/internal/h\"\nfunc f() { h.Run(\"cat testdata/b\") }\n",
		},
		"unresolved in a test": {
			"godaemon/internal/p/p_test.go": "package p\nimport \"runtime\"\nfunc f() { runtime.Caller(0) }\n",
		},
	}
	for name, files := range cases {
		repo := t.TempDir()
		files["godaemon/go.mod"] = "module example.com/m\n"
		files["scripts/agm.py"] = ""
		for rel, body := range files {
			path := filepath.Join(repo, rel)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		godaemon := filepath.Join(repo, "godaemon")
		if got := uncachedProblems(t, godaemon, repo, map[string]bool{}, nil, nil); len(got) == 0 {
			t.Errorf("%s: not caught", name)
		}
		if got := uncachedProblems(t, godaemon, repo, map[string]bool{"internal/p": true}, nil, nil); len(got) != 0 {
			t.Errorf("%s: still reported when listed: %q", name, got)
		}
	}
}

func loadUncached(t *testing.T, path, godaemon string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		entry := strings.Join(fields, "/")
		if _, err := os.Stat(filepath.Join(godaemon, entry)); err != nil || len(fields) > 2 {
			t.Fatalf("%s: bad line %q", uncachedRel, line)
		}
		listed[entry] = true
	}
	return listed
}

func uncachedProblems(t *testing.T, godaemon, repo string, listed, unresolved map[string]bool, starts map[string]int) []string {
	t.Helper()
	var out []string
	isListed := func(rel string) bool { return listed[rel] || listed[filepath.ToSlash(filepath.Dir(rel))] }
	inModule := func(repoPath string) string {
		rel, err := filepath.Rel(godaemon, filepath.Join(repo, repoPath))
		if err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(rel)
	}
	refs, problems := scanReads(t, godaemon, repo, true)
	for _, ref := range sortedRefs(refs) {
		if rel := inModule(ref.test); !isListed(rel) {
			out = append(out, rel+" reads outside the module: "+ref.source)
		}
	}
	for _, problem := range problems {
		path, _, _ := strings.Cut(problem, " ")
		rel := inModule(strings.TrimSuffix(path, ":"))
		if !isListed(rel) && !unresolved[rel] {
			out = append(out, problem)
		}
	}
	got := processSites(t, godaemon, listed)
	for _, pkg := range slices.Sorted(maps.Keys(got)) {
		if !listed[pkg] && got[pkg] != starts[pkg] {
			out = append(out, pkg+" has "+strconv.Itoa(got[pkg])+" process start sites in tests, reviewed "+strconv.Itoa(starts[pkg]))
		}
	}
	for _, pkg := range slices.Sorted(maps.Keys(starts)) {
		if got[pkg] == 0 {
			out = append(out, pkg+" is reviewed but starts no process any more")
		}
	}
	return out
}

type funcRef struct{ pkg, name string }

func processSites(t *testing.T, godaemon string, listed map[string]bool) map[string]int {
	t.Helper()
	mod, err := os.ReadFile(filepath.Join(godaemon, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, _ := strings.Cut(string(mod), "module ")
	module, _, _ := strings.Cut(after, "\n")
	type source struct {
		pkg, rel string
		file     *ast.File
	}
	var sources []source
	err = filepath.WalkDir(godaemon, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(godaemon, path)
		if err != nil {
			return err
		}
		sources = append(sources, source{filepath.ToSlash(filepath.Dir(rel)), filepath.ToSlash(rel), file})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	starters := map[funcRef]bool{}
	direct := func(call *ast.CallExpr) bool {
		switch selectorName(call.Fun) {
		case "exec.Command", "exec.CommandContext", "os.StartProcess", "syscall.Exec", "syscall.ForkExec", "syscall.StartProcess", "pty.Start":
			return true
		}
		return false
	}
	starts := func(s source, imports map[string]string, call *ast.CallExpr) bool {
		if direct(call) {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			return starters[funcRef{s.pkg, fun.Name}]
		case *ast.SelectorExpr:
			x, ok := fun.X.(*ast.Ident)
			return ok && starters[funcRef{imports[x.Name], fun.Sel.Name}]
		}
		return false
	}
	importsOf := func(f *ast.File) map[string]string {
		out := map[string]string{}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			pkg, ok := strings.CutPrefix(path, module+"/")
			if !ok {
				continue
			}
			name := pkg[strings.LastIndex(pkg, "/")+1:]
			if imp.Name != nil {
				name = imp.Name.Name
			}
			out[name] = pkg
		}
		return out
	}
	calls := func(n ast.Node, visit func(*ast.CallExpr)) {
		ast.Inspect(n, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				visit(call)
			}
			return true
		})
	}
	for grew := true; grew; {
		grew = false
		for _, s := range sources {
			imports := importsOf(s.file)
			for _, decl := range s.file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv != nil || starters[funcRef{s.pkg, fn.Name.Name}] {
					continue
				}
				calls(fn, func(call *ast.CallExpr) {
					if starts(s, imports, call) && !starters[funcRef{s.pkg, fn.Name.Name}] {
						starters[funcRef{s.pkg, fn.Name.Name}] = true
						grew = true
					}
				})
			}
		}
	}
	count := map[string]int{}
	for _, s := range sources {
		if !strings.HasSuffix(s.rel, "_test.go") || listed[s.rel] {
			continue
		}
		imports := importsOf(s.file)
		calls(s.file, func(call *ast.CallExpr) {
			if starts(s, imports, call) {
				count[s.pkg]++
			}
		})
	}
	return count
}
