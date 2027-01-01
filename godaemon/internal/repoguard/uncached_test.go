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

var reviewedStarts = map[string]bool{
	"cmd/agents-managerd-go":              true,
	"contract":                            true,
	"internal/agycopy":                    true,
	"internal/agylive":                    true,
	"internal/api/aiapi":                  true,
	"internal/api/aitext":                 true,
	"internal/api/botops":                 true,
	"internal/api/buildslots":             true,
	"internal/api/cclass":                 true,
	"internal/api/core":                   true,
	"internal/api/deploy":                 true,
	"internal/api/github":                 true,
	"internal/api/hostchain":              true,
	"internal/api/hostcrud":               true,
	"internal/api/hostgh":                 true,
	"internal/api/hostherdr":              true,
	"internal/api/hostidentity":           true,
	"internal/api/hostlogin":              true,
	"internal/api/hostupdate":             true,
	"internal/api/lineage":                true,
	"internal/api/meetingapi":             true,
	"internal/api/misc":                   true,
	"internal/api/miscreads":              true,
	"internal/api/miscwrites":             true,
	"internal/api/outbox":                 true,
	"internal/api/panes":                  true,
	"internal/api/peers":                  true,
	"internal/api/pickapi":                true,
	"internal/api/projgit":                true,
	"internal/api/quotaapi":               true,
	"internal/api/releasetriage":          true,
	"internal/api/rewind":                 true,
	"internal/api/schedules":              true,
	"internal/api/share":                  true,
	"internal/apibot/anthropic":           true,
	"internal/apibot/apicap":              true,
	"internal/apibot/core":                true,
	"internal/apibot/core/pricing":        true,
	"internal/apibot/openai":              true,
	"internal/apibot/preflight":           true,
	"internal/apibot/runtime":             true,
	"internal/apibot/tools":               true,
	"internal/apibot/turnenv":             true,
	"internal/appstate":                   true,
	"internal/auth":                       true,
	"internal/bottrash":                   true,
	"internal/cacheclock":                 true,
	"internal/calltalk":                   true,
	"internal/changelog":                  true,
	"internal/cmd/hook":                   true,
	"internal/cmd/statusline":             true,
	"internal/codexhook":                  true,
	"internal/config":                     true,
	"internal/configcheck":                true,
	"internal/deploynow":                  true,
	"internal/deploywait":                 true,
	"internal/deploywhatsnew":             true,
	"internal/extaccess":                  true,
	"internal/github":                     true,
	"internal/gitsh":                      true,
	"internal/groklive":                   true,
	"internal/herdr":                      true,
	"internal/herdrport":                  true,
	"internal/hookinbox":                  true,
	"internal/hostauth":                   true,
	"internal/hostbaseline":               true,
	"internal/hostexec":                   true,
	"internal/hosts":                      true,
	"internal/hosts/hostloops":            true,
	"internal/hosts/mgr":                  true,
	"internal/hostwire":                   true,
	"internal/idalias":                    true,
	"internal/intents":                    true,
	"internal/keepwarm":                   true,
	"internal/killguard":                  true,
	"internal/ledger/ingest":              true,
	"internal/lifecycle/agyimages":        true,
	"internal/lifecycle/agytty":           true,
	"internal/lifecycle/askanswers":       true,
	"internal/lifecycle/clihooks":         true,
	"internal/lifecycle/codexwarnings":    true,
	"internal/lifecycle/compaction":       true,
	"internal/lifecycle/composerdraft":    true,
	"internal/lifecycle/delivery":         true,
	"internal/lifecycle/hookproc":         true,
	"internal/lifecycle/hookrecv":         true,
	"internal/lifecycle/lateproof":        true,
	"internal/lifecycle/lcaux":            true,
	"internal/lifecycle/limitmenu":        true,
	"internal/lifecycle/live":             true,
	"internal/lifecycle/messages":         true,
	"internal/lifecycle/observed":         true,
	"internal/lifecycle/observewire":      true,
	"internal/lifecycle/owed":             true,
	"internal/lifecycle/poller":           true,
	"internal/lifecycle/prompt":           true,
	"internal/lifecycle/queue":            true,
	"internal/lifecycle/recheck":          true,
	"internal/lifecycle/remoterollout":    true,
	"internal/lifecycle/rmconfirm":        true,
	"internal/lifecycle/runwire":          true,
	"internal/lifecycle/sendwire":         true,
	"internal/lifecycle/setup":            true,
	"internal/lifecycle/spoolreplay":      true,
	"internal/lifecycle/start":            true,
	"internal/lifecycle/stop":             true,
	"internal/lifecycle/stuckturns":       true,
	"internal/lifecycle/surveydismiss":    true,
	"internal/lifecycle/transcript":       true,
	"internal/lifecycle/turnerror":        true,
	"internal/lifecycle/turnports":        true,
	"internal/localfs":                    true,
	"internal/meeting":                    true,
	"internal/meeting/intro":              true,
	"internal/meeting/joiner":             true,
	"internal/memproc":                    true,
	"internal/metaautostop":               true,
	"internal/msgtranslate":               true,
	"internal/muse":                       true,
	"internal/outbox/remote":              true,
	"internal/pendingquestion":            true,
	"internal/ports":                      true,
	"internal/projection":                 true,
	"internal/promptcache":                true,
	"internal/quotaagy":                   true,
	"internal/relay/pickrules":            true,
	"internal/resetsnooze":                true,
	"internal/runners/agyauth":            true,
	"internal/runners/agyinstall":         true,
	"internal/runners/cliupdate":          true,
	"internal/runners/codexmigration":     true,
	"internal/runners/dboptimize":         true,
	"internal/runners/dbpool":             true,
	"internal/runners/events":             true,
	"internal/runners/ghauth":             true,
	"internal/runners/herdrintegration":   true,
	"internal/runners/identitykind":       true,
	"internal/runners/identitylogin":      true,
	"internal/runners/identitysync":       true,
	"internal/runners/paneidentity":       true,
	"internal/runners/promote":            true,
	"internal/runners/quota":              true,
	"internal/runners/reconcile":          true,
	"internal/runners/relay":              true,
	"internal/runners/remotepurge":        true,
	"internal/runners/remotetrash":        true,
	"internal/runners/rewind":             true,
	"internal/runners/runaux":             true,
	"internal/runners/runwire":            true,
	"internal/runners/shellidentity":      true,
	"internal/runners/shimrefresh":        true,
	"internal/runners/supapi":             true,
	"internal/runners/toolinstall":        true,
	"internal/runners/updatechain":        true,
	"internal/runtimeoverlay":             true,
	"internal/schedules":                  true,
	"internal/services/ai/balance":        true,
	"internal/services/ai/changelogtext":  true,
	"internal/services/ai/claudeapi":      true,
	"internal/services/ai/consolebalance": true,
	"internal/services/ai/review":         true,
	"internal/services/ai/voice":          true,
	"internal/share/admin":                true,
	"internal/share/compose":              true,
	"internal/share/portal":               true,
	"internal/share/svgcheck":             true,
	"internal/shellstream":                true,
	"internal/supervisor/maint":           true,
	"internal/supervisor/responder":       true,
	"internal/supervisor/supwire":         true,
	"internal/supervisorinbox":            true,
	"internal/tools":                      true,
	"internal/transcriptread":             true,
	"internal/transcriptstage":            true,
	"internal/trust":                      true,
	"internal/turbo":                      true,
	"internal/turbo/turbostate":           true,
	"internal/upstreamupdate":             true,
	"internal/voicecall":                  true,
	"internal/webpush":                    true,
	"internal/winenv":                     true,
	"internal/ws":                         true,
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
			"godaemon/internal/h/h.go":      "package h\nimport \"os/exec\"\nfunc Run(s string) { exec.Command(\"sh\", \"-c\", s) }\n",
			"godaemon/internal/p/p_test.go": "package p\nimport \"example.com/m/internal/h\"\nfunc f() { h.Run(\"cat testdata/b\") }\n",
		},
		"method starts it": {
			"godaemon/internal/p/p_test.go": "package p\nimport \"os/exec\"\ntype s struct{}\nfunc (s) Run() { exec.Command(\"sh\", \"-c\", \"cat testdata/b\") }\n",
		},
		"method calls a starter": {
			"godaemon/internal/p/p_test.go": "package p\nimport \"os/exec\"\ntype s struct{}\nfunc run() { exec.Command(\"sh\", \"-c\", \"cat testdata/b\") }\nfunc (s) Run() { run() }\n",
		},
		"function in a variable": {
			"godaemon/internal/p/p_test.go": "package p\nimport \"os/exec\"\nvar Run = func() { exec.Command(\"sh\", \"-c\", \"cat testdata/b\") }\n",
		},
		"command as a value": {
			"godaemon/internal/p/p_test.go": "package p\nimport \"os/exec\"\nfunc f() { start := exec.Command; start(\"sh\", \"-c\", \"cat testdata/b\") }\n",
		},
		"aliased import": {
			"godaemon/internal/p/p_test.go": "package p\nimport osx \"os/exec\"\nfunc f() { osx.Command(\"sh\", \"-c\", \"cat testdata/b\") }\n",
		},
		"struct literal": {
			"godaemon/internal/p/p_test.go": "package p\nimport \"os/exec\"\nfunc f() { _ = &exec.Cmd{Path: \"/bin/sh\"} }\n",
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

func uncachedProblems(t *testing.T, godaemon, repo string, listed, unresolved, starts map[string]bool) []string {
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
		if !listed[pkg] && !starts[pkg] {
			out = append(out, pkg+" can start a process in tests and is not reviewed")
		}
	}
	for _, pkg := range slices.Sorted(maps.Keys(starts)) {
		if !got[pkg] {
			out = append(out, pkg+" is reviewed but starts no process any more")
		}
	}
	return out
}

func processSites(t *testing.T, godaemon string, listed map[string]bool) map[string]bool {
	t.Helper()
	mod, err := os.ReadFile(filepath.Join(godaemon, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, _ := strings.Cut(string(mod), "module ")
	module, _, _ := strings.Cut(after, "\n")
	starters, tested, uses := map[string]bool{}, map[string]bool{}, map[string][]string{}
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
		rel = filepath.ToSlash(rel)
		pkg, test := filepath.ToSlash(filepath.Dir(rel)), strings.HasSuffix(rel, "_test.go")
		if test && !listed[rel] {
			tested[pkg] = true
		}
		for _, imp := range file.Imports {
			name, _ := strconv.Unquote(imp.Path.Value)
			if name == "os/exec" || name == "github.com/creack/pty" {
				starters[pkg] = true
			}
			if dep, ok := strings.CutPrefix(name, module+"/"); ok && test {
				uses[pkg] = append(uses[pkg], dep)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				switch selectorName(sel) {
				case "os.StartProcess", "syscall.Exec", "syscall.ForkExec", "syscall.StartProcess":
					starters[pkg] = true
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for pkg := range tested {
		if starters[pkg] || slices.ContainsFunc(uses[pkg], func(dep string) bool { return starters[dep] }) {
			found[pkg] = true
		}
	}
	return found
}
