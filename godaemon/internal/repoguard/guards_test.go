package repoguard_test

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

const (
	guardsRel = "scripts/ci-go-guards.txt"
	cmdRel    = "cmd/agents-managerd-go"
)

var notSourceReads = map[string]bool{
	cmdRel + "/http_surface_test.go\t../../contract": true,
	cmdRel + "/live_authz_test.go\t../../contract":   true,
	"internal/deploynow\t..":                         true,
	"internal/fsbound\t..":                           true,
	"internal/lifecycle/rmconfirm\t..":               true,
}

func TestEveryTestThatReadsOtherPackagesSourceIsAlwaysRun(t *testing.T) {
	godaemon, repo := absDir(t, godaemonRel), absDir(t, repoRel)
	listed := loadGuards(t, filepath.Join(repo, guardsRel), godaemon)
	readers := sourceReaders(t, godaemon)
	if len(readers) == 0 {
		t.Fatal("no test reads another package's source; the scanner is broken")
	}
	var problems []string
	for _, key := range sortedKeys(readers) {
		entry, why, _ := strings.Cut(key, "\t")
		if notSourceReads[key] || listed[entry] {
			continue
		}
		problems = append(problems, entry+" reads "+why)
	}
	if !listed["internal/repoguard"] {
		problems = append(problems, "internal/repoguard itself is missing")
	}
	if len(problems) > 0 {
		t.Fatalf("these tests read Go source outside what imports show, so a scoped run would skip them; add them to %s:\n%s", guardsRel, strings.Join(problems, "\n"))
	}
}

func TestSourceReaderScan(t *testing.T) {
	root := t.TempDir()
	for rel, body := range map[string]string{
		"internal/a/a.go":                    "package a\n",
		"internal/tree/tree_test.go":         "package tree\nfunc f() { scan(filepath.Join(\"..\", \"..\")) }\n",
		"internal/one/one_test.go":           "package one\nfunc f() { os.ReadFile(\"../a/a.go\") }\n",
		"internal/data/data_test.go":         "package data\nfunc f() { os.ReadFile(\"../a/fresh.sql\"); os.ReadFile(\"own.go\") }\n",
		"internal/data/own.go":               "package data\n",
		cmdRel + "/wire.go":                  "package main\n",
		cmdRel + "/glob_test.go":             "package main\nfunc f() { filepath.Glob(\"wire*.go\") }\n",
		cmdRel + "/plain_test.go":            "package main\nfunc f() { os.ReadDir(\"/tmp\"); g(\".\") }\n",
		"internal/glob/deep/glob_test.go":    "package deep\nfunc f() { filepath.Glob(\"../../a/*.go\") }\n",
		"internal/missing/missing_test.go":   "package missing\nfunc f() { os.ReadFile(\"../../etc/x.go\") }\n",
		"internal/unknown/unknown_test.go":   "package unknown\nfunc f(n string) { os.ReadFile(filepath.Join(\"..\", n, \"x.go\")) }\n",
		"internal/imports/list_test.go":      "package imports\nfunc f() { exec.Command(\"go\", \"list\", \"./...\") }\n",
		"internal/imports2/gitlist_test.go":  "package imports2\nfunc f() { exec.Command(\"git\", \"ls-files\") }\n",
		"internal/imports3/gitplain_test.go": "package imports3\nfunc f() { exec.Command(\"git\", \"status\") }\n",
	} {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entries := map[string]bool{}
	for key := range sourceReaders(t, root) {
		entry, _, _ := strings.Cut(key, "\t")
		entries[entry] = true
	}
	want := cmdRel + "/glob_test.go internal/glob/deep internal/imports internal/imports2 internal/one internal/tree internal/unknown"
	if got := strings.Join(sortedKeys(entries), " "); got != want {
		t.Errorf("readers = %s\nwant      %s", got, want)
	}
}

func loadGuards(t *testing.T, path, godaemon string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, line := range strings.Fields(string(b)) {
		if _, err := os.Stat(filepath.Join(godaemon, line)); err != nil {
			t.Errorf("%s lists %s, which does not exist", guardsRel, line)
		}
		listed[line] = true
	}
	return listed
}

func sourceReaders(t *testing.T, godaemon string) map[string]bool {
	t.Helper()
	self, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]map[string]*ast.File{}
	err = filepath.WalkDir(godaemon, func(path string, d fs.DirEntry, err error) error {
		dir := filepath.Dir(path)
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || dir == self {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if dirs[dir] == nil {
			dirs[dir] = map[string]*ast.File{}
		}
		dirs[dir][path] = f
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for dir, files := range dirs {
		pkg := packageScope(files)
		inCmd := dir == filepath.Join(godaemon, filepath.FromSlash(cmdRel))
		for path, f := range files {
			if !strings.HasSuffix(path, "_test.go") {
				continue
			}
			entry := relSlash(t, godaemon, dir)
			if inCmd {
				entry = relSlash(t, godaemon, path)
			}
			add := func(v value) {
				if hasSource(filepath.Join(dir, v.path)) {
					found[entry+"\t"+filepath.ToSlash(v.path)] = true
				}
			}
			for _, v := range sinkValues(f, pkg) {
				clean := filepath.Clean(v.path)
				if bareParent(clean) || !strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
					continue
				}
				if abs := filepath.Join(dir, clean); within(abs, godaemon) && !within(abs, dir) {
					add(v)
				}
			}
			for _, decl := range f.Decls {
				env := localScope(decl, pkg)
				for _, call := range callsIn(decl) {
					if isPathBuilder(call) {
						continue
					}
					for _, arg := range call.Args {
						if v, ok := eval(arg, env); ok && bareParent(filepath.Clean(v.path)) {
							if abs := filepath.Join(dir, v.path); within(abs, godaemon) {
								add(v)
							}
						}
					}
				}
			}
			for _, call := range callsIn(f) {
				if tool := listsTree(call); tool != "" {
					found[entry+"\t"+tool] = true
				}
				if inCmd && readsFiles(call) {
					for _, arg := range call.Args {
						if v, ok := eval(arg, pkg); ok && v.complete && !filepath.IsAbs(v.path) && v.path != "" {
							add(v)
						}
					}
				}
			}
		}
	}
	return found
}

func bareParent(path string) bool {
	return strings.Trim(filepath.ToSlash(path), "./") == "" && strings.HasPrefix(path, "..")
}

func callsIn(f ast.Node) []*ast.CallExpr {
	var calls []*ast.CallExpr
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			calls = append(calls, call)
		}
		return true
	})
	return calls
}

func readsFiles(call *ast.CallExpr) bool {
	switch selectorName(call.Fun) {
	case "os.ReadFile", "os.ReadDir", "os.Open", "os.DirFS", "filepath.Glob", "filepath.WalkDir", "filepath.Walk", "parser.ParseFile", "parser.ParseDir":
		return true
	}
	return false
}

func listsTree(call *ast.CallExpr) string {
	if selectorName(call.Fun) == "packages.Load" {
		return "packages.Load"
	}
	var words []string
	for _, arg := range call.Args {
		if v, ok := eval(arg, nil); ok {
			words = append(words, v.path)
		}
	}
	line := strings.Join(words, " ")
	for _, tool := range []string{"go list", "go vet", "go build", "git ls-files", "git grep"} {
		if line == tool || strings.HasPrefix(line, tool+" ") {
			return line
		}
	}
	return ""
}

func hasSource(path string) bool {
	matches := []string{path}
	if strings.ContainsAny(path, "*?[") {
		matches, _ = filepath.Glob(path)
	}
	for _, m := range matches {
		found := false
		_ = filepath.WalkDir(m, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(p, ".go") {
				found = true
				return filepath.SkipAll
			}
			return nil
		})
		if found {
			return true
		}
	}
	return false
}

func relSlash(t *testing.T, base, path string) string {
	t.Helper()
	rel, err := filepath.Rel(base, path)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(rel)
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
