package repoguard_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const uncachedRel = "scripts/go-uncached.txt"

var reviewedCached = map[string]bool{
	"internal/deploywhatsnew\tdocs/SPEC.md":                                     true,
	"internal/hosts\ttestdata/remote_session_template.txt":                      true,
	"internal/hosts/hostloops\ttestdata/tighten_script.txt":                     true,
	"internal/killguard\ttestdata/kill_guard.sh":                                true,
	"internal/lifecycle/hookproc\ttestdata/claude_2.1.278_pasted_content.jsonl": true,
	"internal/lifecycle/judge\tweb/src/api/index.ts":                            true,
	"internal/lifecycle/remoterollout\ttestdata/codex_async_question_tail.py":   true,
	"internal/lifecycle/setup\treports":                                         true,
	"internal/lifecycle/setup\ttestdata/toml_edit_strings.json":                 true,
	"internal/lifecycle/stop\ttestdata/abort-idle-screen.txt":                   true,
	"internal/outbox/remote\ttestdata/outbox_delete_remote.py":                  true,
	"internal/outbox/remote\ttestdata/outbox_restore_remote.py":                 true,
	"internal/preview\tweb/vite.config.ts":                                      true,
	"internal/supervisor/policy\tdocs/goals/agm-responder-persona.md":           true,
	"internal/supervisor/policy\tdocs/goals/agm-supervisor-persona.md":          true,
	"internal/supervisor/policy\tscripts/agm.py":                                true,
	"internal/supervisor/store\tscripts/agm.py":                                 true,
	"internal/voicecall\talsaplugin/SHA256SUMS":                                 true,
}

type uncachedRead struct {
	pkg, file, path, why string
}

func TestEveryReadTheGoTestCacheCannotSeeIsListedAsUncached(t *testing.T) {
	godaemon, repo := absDir(t, godaemonRel), absDir(t, repoRel)
	listed := loadUncached(t, filepath.Join(repo, uncachedRel), godaemon)
	reads := untrackedReads(t, godaemon, repo)
	if len(reads) == 0 {
		t.Fatal("no untracked read found; the scanner is broken")
	}
	var problems []string
	for _, r := range reads {
		if listed[r.pkg] || listed[r.pkg+"/"+r.file] || reviewedCached[r.pkg+"\t"+r.path] {
			continue
		}
		problems = append(problems, r.pkg+"/"+r.file+": "+r.why+" "+r.path)
	}
	if len(problems) > 0 {
		t.Fatalf("Go does not key a cached test result on these reads; list the package in %s:\n%s", uncachedRel, strings.Join(problems, "\n"))
	}
}

func TestUntrackedReadScan(t *testing.T) {
	repo := t.TempDir()
	godaemon := filepath.Join(repo, "godaemon")
	for rel, body := range map[string]string{
		"docs/spec.md":                          "",
		"scripts/run.sh":                        "",
		"godaemon/internal/up/up_test.go":       "package up\nvar p = \"../../../docs/spec.md\"\n",
		"godaemon/internal/join/join_test.go":   "package join\nvar p = filepath.Join(root, \"scripts\", \"run.sh\")\n",
		"godaemon/internal/child/child_test.go": "package child\nimport \"os/exec\"\nvar c = exec.Command(\"sh\", \"testdata/x.sh\")\n",
		"godaemon/internal/child/testdata/x.sh": "",
		"godaemon/internal/own/own_test.go":     "package own\nvar p = \"testdata/x.txt\"\nvar q = \"../up\"\nvar r = \"scripts\"\n",
		"godaemon/internal/own/testdata/x.txt":  "",
	} {
		path := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, r := range untrackedReads(t, godaemon, repo) {
		got = append(got, r.pkg)
	}
	slices.Sort(got)
	want := []string{"internal/child", "internal/join", "internal/up"}
	if !slices.Equal(slices.Compact(got), want) {
		t.Fatalf("scan = %v, want %v", got, want)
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
		if len(fields) > 2 {
			t.Fatalf("%s: bad line %q", uncachedRel, line)
		}
		if _, err := os.Stat(filepath.Join(godaemon, entry)); err != nil {
			t.Fatalf("%s names something that does not exist: %q", uncachedRel, line)
		}
		listed[entry] = true
	}
	return listed
}

func untrackedReads(t *testing.T, godaemon, repo string) []uncachedRead {
	t.Helper()
	literals := map[string]map[string][]string{}
	spawns, execFiles := map[string]bool{}, map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(godaemon, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(godaemon, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(rel)
		for _, imp := range file.Imports {
			if imp.Path.Value == `"os/exec"` {
				spawns[pkg] = true
				execFiles[path] = true
			}
		}
		if !strings.HasSuffix(path, "_test.go") || pkg == "internal/repoguard" && filepath.Base(path) == "uncached_test.go" {
			return nil
		}
		if literals[pkg] == nil {
			literals[pkg] = map[string][]string{}
		}
		literals[pkg][filepath.Base(path)] = pathLiterals(file)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var reads []uncachedRead
	for pkg, files := range literals {
		dir := filepath.Join(godaemon, pkg)
		for file, values := range files {
			for _, value := range values {
				if target, ok := outsideModule(godaemon, repo, dir, value); ok {
					reads = append(reads, uncachedRead{pkg, file, target, "reads outside the module:"})
					continue
				}
				if (execFiles[filepath.Join(dir, file)] || spawns[pkg] && isScript(value)) && strings.Contains(value, "/") && !strings.HasPrefix(value, "/") && !strings.HasSuffix(value, ".go") {
					if info, err := os.Stat(filepath.Join(dir, value)); err == nil && info.Mode().IsRegular() {
						reads = append(reads, uncachedRead{pkg, file, value, "may hand a child process the repo file"})
					}
				}
			}
		}
	}
	return reads
}

func isScript(path string) bool {
	return slices.Contains([]string{".sh", ".py", ".js", ".mjs", ".ts", ".rb", ".pl"}, filepath.Ext(path))
}

func outsideModule(godaemon, repo, dir, value string) (string, bool) {
	if value == "" || strings.HasPrefix(value, "/") {
		return "", false
	}
	for _, base := range []string{dir, repo} {
		target := filepath.Join(base, value)
		if base == repo && (!strings.Contains(value, "/") || strings.HasPrefix(value, ".")) {
			continue
		}
		if base == dir && !strings.HasPrefix(value, "..") {
			continue
		}
		rel, err := filepath.Rel(repo, target)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		if insideDir(godaemon, target) {
			continue
		}
		if _, err := os.Stat(target); err == nil {
			return filepath.ToSlash(rel), true
		}
	}
	return "", false
}

func insideDir(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func pathLiterals(file *ast.File) []string {
	var out []string
	text := func(e ast.Expr) (string, bool) {
		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(lit.Value)
		return s, err == nil && len(s) < 300 && !strings.ContainsAny(s, "\n\x00")
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.BasicLit:
			if s, ok := text(v); ok {
				out = append(out, s)
			}
		case *ast.CallExpr:
			if sel, ok := v.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Join" {
				var run []string
				for _, arg := range v.Args {
					if s, ok := text(arg); ok {
						run = append(run, s)
						continue
					}
					if len(run) > 1 {
						out = append(out, strings.Join(run, "/"))
					}
					run = nil
				}
				if len(run) > 1 {
					out = append(out, strings.Join(run, "/"))
				}
			}
		}
		return true
	})
	return out
}
