package repoguard_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const crossRel = "scripts/go-cross-reads.tsv"

var callerWithoutRead = map[string]bool{
	"internal/runners/reconcile": true,
	"internal/testdb":            true,
}

type crossRead struct {
	path   string
	reader string
	kind   string
}

func TestEveryCrossPackageFileReadIsInTheSelectionTable(t *testing.T) {
	godaemon, repo := absDir(t, godaemonRel), absDir(t, repoRel)
	rows := loadCrossReads(t, filepath.Join(repo, crossRel))
	guards := loadGuards(t, filepath.Join(repo, guardsRel), godaemon)
	reads, callers := scanCrossReads(t, godaemon)
	if len(reads) == 0 {
		t.Fatal("no cross-package reads found; the scanner is broken")
	}
	var problems []string
	for r := range reads {
		if !guards[r.reader] && !covered(rows, r) {
			problems = append(problems, r.path+"|"+r.reader+"|"+r.kind)
		}
	}
	for dir := range callers {
		if !guards[dir] && !callerWithoutRead[dir] {
			problems = append(problems, dir+" uses runtime.Caller: add its reads to "+crossRel+" and list it in callerWithoutRead")
		}
	}
	for _, row := range rows {
		if _, err := os.Stat(filepath.Join(godaemon, row.path)); err != nil {
			t.Errorf("%s names %s, which does not exist", crossRel, row.path)
		}
		if _, err := os.Stat(filepath.Join(godaemon, row.reader)); err != nil || (row.kind != "code" && row.kind != "test") {
			t.Errorf("%s has a bad row for %s|%s|%s", crossRel, row.path, row.reader, row.kind)
		}
	}
	if len(problems) > 0 {
		t.Fatalf("packages read files of other packages that test selection does not know; add these rows to %s:\n%s", crossRel, strings.Join(sortedKeys(toSet(problems)), "\n"))
	}
}

func TestCrossReadScan(t *testing.T) {
	root := t.TempDir()
	for rel, body := range map[string]string{
		"a/testdata/one.txt":      "x",
		"a/testdata/two.txt":      "x",
		"a/a.go":                  "package a\n",
		"b/b_test.go":             "package b\nfunc f(n string) { os.ReadFile(\"../a/testdata/\" + n) }\n",
		"c/c.go":                  "package c\nfunc f() { os.ReadFile(filepath.Join(\"..\", \"a\", \"testdata\", \"one.txt\")) }\n",
		"d/d_test.go":             "package d\nfunc f() { os.ReadFile(\"../a/a.go\"); os.ReadFile(\"testdata/own.txt\") }\n",
		"e/e.go":                  "package e\nfunc f() { runtime.Caller(0) }\n",
		"f/testdata/skip.go":      "package skip\nfunc f() { os.ReadFile(\"../../a/testdata/one.txt\") }\n",
		"g/g_test.go":             "package g\nfunc f() { os.ReadFile(\"../missing/testdata/one.txt\") }\n",
		"h/deep/h_test.go":        "package deep\nconst p = \"../../a/testdata/two.txt\"\n\nfunc f() { os.ReadFile(p) }\n",
		"i/testdata/self.txt":     "x",
		"i/i_test.go":             "package i\nfunc f() { os.ReadFile(\"../i/testdata/self.txt\") }\n",
		"j/j_test.go":             "package j\nfunc f() { os.ReadFile(\"sub/testdata/deep.txt\"); os.ReadFile(\"testdata/own.txt\") }\n",
		"j/testdata/own.txt":      "x",
		"j/sub/sub.go":            "package sub\n",
		"j/sub/testdata/deep.txt": "x",
		"k/k_test.go":             "package k\nfunc f(n string) { os.ReadDir(filepath.Join(\"sub\", n)) }\n",
		"k/sub/sub.go":            "package sub\n",
		"k/sub/data.txt":          "x",
	} {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads, callers := scanCrossReads(t, root)
	got := map[string]bool{}
	for r := range reads {
		got[r.path+"|"+r.reader+"|"+r.kind] = true
	}
	want := "a/testdata/one.txt|c|code a/testdata/two.txt|h/deep|test a/testdata|b|test j/sub/testdata/deep.txt|j|test k/sub|k|test"
	if joined := strings.Join(sortedKeys(got), " "); joined != want {
		t.Errorf("reads = %s\nwant    %s", joined, want)
	}
	if joined := strings.Join(sortedKeys(callers), " "); joined != "e" {
		t.Errorf("callers = %s", joined)
	}
	rows := []crossRead{{"a/testdata", "b", "test"}, {"a/testdata/one.txt", "c", "test"}}
	if !covered(rows, crossRead{"a/testdata/x", "b", "test"}) || covered(rows, crossRead{"a/testdata/one.txt", "c", "code"}) || covered(rows, crossRead{"a", "b", "test"}) {
		t.Error("covered must match reader, kind and path prefix")
	}
}

func toSet(values []string) map[string]bool {
	set := map[string]bool{}
	for _, v := range values {
		set[v] = true
	}
	return set
}

func covered(rows []crossRead, r crossRead) bool {
	for _, row := range rows {
		if row.reader == r.reader && (row.kind == r.kind || row.kind == "code") && (r.path == row.path || strings.HasPrefix(r.path, row.path+"/")) {
			return true
		}
	}
	return false
}

func loadCrossReads(t *testing.T, path string) []crossRead {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []crossRead
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "|")
		if len(fields) != 3 {
			t.Fatalf("%s: row %q does not have 3 fields", path, line)
		}
		rows = append(rows, crossRead{fields[0], fields[1], fields[2]})
	}
	return rows
}

func scanCrossReads(t *testing.T, godaemon string) (map[crossRead]bool, map[string]bool) {
	t.Helper()
	self, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]map[string]*ast.File{}
	err = filepath.WalkDir(godaemon, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		dir := filepath.Dir(path)
		if d.IsDir() || !strings.HasSuffix(path, ".go") || dir == self {
			return nil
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
	reads := map[crossRead]bool{}
	callers := map[string]bool{}
	for dir, files := range dirs {
		pkg := packageScope(files)
		reader := relSlash(t, godaemon, dir)
		for path, f := range files {
			kind := "code"
			if strings.HasSuffix(path, "_test.go") {
				kind = "test"
			}
			if usesRuntimeCaller(f) {
				callers[reader] = true
			}
			add := func(v value) {
				clean := filepath.Clean(v.path)
				if v.path == "" || filepath.IsAbs(clean) || clean == "." || bareParent(clean) {
					return
				}
				abs := filepath.Join(dir, clean)
				if within(abs, godaemon) && readsForeignData(godaemon, dir, abs) {
					reads[crossRead{relSlash(t, godaemon, abs), reader, kind}] = true
				}
			}
			for _, v := range sinkValues(f, pkg) {
				if clean := filepath.ToSlash(filepath.Clean(v.path)); strings.Contains(clean, "/") {
					add(v)
				}
			}
			for _, decl := range f.Decls {
				env := localScope(decl, pkg)
				for _, call := range callsIn(decl) {
					if !readsFiles(call) {
						continue
					}
					for _, arg := range call.Args {
						if v, ok := eval(arg, env); ok {
							add(v)
						}
					}
				}
			}
		}
	}
	return reads, callers
}

func usesRuntimeCaller(f *ast.File) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && selectorName(sel) == "runtime.Caller" {
			found = true
		}
		return !found
	})
	return found
}

func readsForeignData(godaemon, reader, target string) bool {
	matches := []string{target}
	if strings.ContainsAny(target, "*?[") {
		matches, _ = filepath.Glob(target)
	}
	for _, m := range matches {
		found := false
		_ = filepath.WalkDir(m, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && !strings.HasSuffix(p, ".go") && ownerDir(godaemon, p) != reader {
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

func ownerDir(godaemon, file string) string {
	dir := filepath.Dir(file)
	if rel, err := filepath.Rel(godaemon, dir); err == nil {
		parts := strings.Split(filepath.ToSlash(rel), "/")
		for i, part := range parts {
			if part == "testdata" {
				dir = filepath.Join(godaemon, filepath.Join(parts[:i]...))
				break
			}
		}
	}
	for within(dir, godaemon) && dir != godaemon {
		if sources, _ := filepath.Glob(filepath.Join(dir, "*.go")); len(sources) > 0 {
			break
		}
		dir = filepath.Dir(dir)
	}
	return dir
}

func TestEveryGoModuleFileTriggersGoCI(t *testing.T) {
	godaemon, repo := absDir(t, godaemonRel), absDir(t, repoRel)
	rules := loadRules(t, filepath.Join(repo, rulesRel))
	var problems []string
	err := filepath.WalkDir(godaemon, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if file := relSlash(t, repo, path); ciProblem(rules, file) != "" {
			problems = append(problems, file+": "+ciProblem(rules, file))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Fatalf("files Go may embed or read do not run the go part:\n%s", strings.Join(problems, "\n"))
	}
}
