package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	gh "github.com/Eden-Sun/agents-manager/godaemon/internal/github"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const p18Base = "/api/projects/p/issues"
const p18Fields = " --json number,title,state,labels,url,updatedAt,author,body"

type p18Call struct {
	script string
	out    ports.ExecResult
}

type p18Exec struct {
	ports.HostExecPort
	t     *testing.T
	calls []p18Call
	next  int
}

func (e *p18Exec) Exec(_ context.Context, f ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	e.t.Helper()
	if e.next >= len(e.calls) {
		e.t.Fatalf("unexpected exec: %s", cmd)
	}
	call := e.calls[e.next]
	e.next++
	if f.HostID != hosts.LocalHost || f.Generation != 17 || stdin != nil || !strings.Contains(cmd, call.script) {
		e.t.Fatalf("exec = %+v %q stdin %q, want local generation 17 and %q", f, cmd, stdin, call.script)
	}
	return call.out, nil
}

func p18Routes(t *testing.T, calls ...p18Call) (http.Handler, *p18Exec) {
	t.Helper()
	store, path := testdb.ShadowStore(t, "INSERT INTO projects (id,path,label,host,created_at) VALUES ('p','/fixture/parent','fixture','local','2026-12-01T00:00:00Z');")
	conn, err := db.Open(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	log := portstest.NewCallLog()
	exec := &p18Exec{HostExecPort: portstest.NewFakeHostExecPort(log), t: t, calls: calls}
	a := portstest.NewFakeHostAuthority(nil)
	a.SetLive(hosts.LocalHost, 17)
	d := gh.NewDetector(gh.Deps{
		Store: store, Exec: exec, Auth: a, Remote: func(ports.HostID) (hosts.HostCfg, bool) { return hosts.HostCfg{}, false },
		Clock: portstest.NewFakeClock(1797033600000), Cache: gh.NewCache(), Issues: gh.NewIssuesCache(), Submodules: gh.NewSubmodulesCache(),
	})
	if !Configure(d) {
		t.Fatal("GitHub detector was not configured")
	}
	t.Cleanup(Reset)
	t.Cleanup(func() {
		if exec.next != len(calls) || len(log.Snapshot()) != 0 {
			t.Errorf("executed %d of %d calls and extra effects = %+v", exec.next, len(calls), log.Snapshot())
		}
	})
	unhandled := depstest.Live(t, deps.Deps{DB: conn, UIToken: auth.Fixed("fixture-github")})
	t.Cleanup(func() {
		if seen := unhandled.Seen(); len(seen) != 0 {
			t.Errorf("GitHub requests that reached no Go handler: %v", seen)
		}
	})
	return routes.Handler(http.NotFoundHandler()), exec
}

func p18Get(t *testing.T, h http.Handler, path string, status int, out any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("X-AM-Token", "fixture-github")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if err := json.Unmarshal(w.Body.Bytes(), out); w.Code != status || err != nil {
		t.Fatalf("%s: status = %d, body = %s (%v), want %d", path, w.Code, w.Body, err, status)
	}
}

func p18Origin() p18Call {
	return p18Call{"git -C '/fixture/parent' remote get-url origin", ports.ExecResult{Stdout: "git@github.com:fixture-owner/parent.git\n"}}
}

func p18Submodules(out string) p18Call {
	return p18Call{"git config -z --file .gitmodules", ports.ExecResult{Stdout: out}}
}

func p18List(repo string) string {
	return "gh issue list --repo 'fixture-owner/" + repo + "' --state open --limit 30" + p18Fields
}

func TestGitHubIssueRoutesKeepTheParentAndSubmoduleCachesSeparate(t *testing.T) {
	h, exec := p18Routes(t,
		p18Origin(),
		p18Call{p18List("parent"), ports.ExecResult{Stdout: `[{"number":3,"title":"Parent issue","body":"parent body"}]`}},
		p18Submodules("vendor/child\x00https://github.com/fixture-owner/child.git\x00"),
		p18Call{p18List("child"), ports.ExecResult{Stdout: `[{"number":7,"title":"Child issue","body":"child body"}]`}},
	)
	for _, tc := range []struct {
		query, repo, repoPath, title string
		number, calls                int
	}{
		{"", "parent", "", "Parent issue", 3, 2},
		{"?repo=vendor/child", "child", "vendor/child", "Child issue", 7, 4},
		{"", "parent", "", "Parent issue", 3, 4},
		{"?repo=vendor/child", "child", "vendor/child", "Child issue", 7, 4},
	} {
		var got struct {
			Project  string `json:"project_id"`
			Repo     string
			RepoPath string `json:"repo_path"`
			Source   string
			Issues   []struct {
				Number int
				Title  string
			}
		}
		p18Get(t, h, p18Base+tc.query, http.StatusOK, &got)
		if got.Project != "p" || got.Repo != "fixture-owner/"+tc.repo || got.RepoPath != tc.repoPath || got.Source != "gh" ||
			len(got.Issues) != 1 || got.Issues[0].Number != tc.number || got.Issues[0].Title != tc.title || exec.next != tc.calls {
			t.Fatalf("%s: issue list = %+v, exec calls = %d, want %+v", tc.query, got, exec.next, tc)
		}
	}
}

func TestGitHubIssueRoutesRefuseAnUncheckedSubmoduleWithoutLookingUpTheParent(t *testing.T) {
	for _, endpoint := range []string{"list", "detail"} {
		t.Run(endpoint, func(t *testing.T) {
			h, _ := p18Routes(t, p18Submodules("vendor/unchecked\x00\x00"))
			path := p18Base
			if endpoint == "detail" {
				path += "/7"
			}
			var got struct{ Error, Message string }
			p18Get(t, h, path+"?repo=vendor/unchecked", http.StatusBadRequest, &got)
			if got.Error != "bad_request" || got.Message != "submodule `vendor/unchecked` has no GitHub origin" {
				t.Fatalf("unchecked submodule = %+v", got)
			}
		})
	}
}

func TestGitHubIssueRoutesReportAuthenticationAndInvalidJSON(t *testing.T) {
	for _, tc := range []struct {
		name, hint string
		reply      ports.ExecResult
	}{
		{"Unauthenticated", "gh 未登入", ports.ExecResult{ExitCode: 1, Stderr: "To get started with GitHub CLI, please run: gh auth login"}},
		{"InvalidJSON", "gh 回的不是 JSON", ports.ExecResult{Stdout: "not a JSON value"}},
	} {
		for _, endpoint := range []string{"list", "detail"} {
			t.Run(tc.name+"/"+endpoint, func(t *testing.T) {
				path, script := p18Base, p18List("parent")
				body := `{"number":7,"title":"Recovered"}`
				if endpoint == "detail" {
					path += "/7"
					script = "gh issue view 7 --repo 'fixture-owner/parent'" + p18Fields
				} else {
					body = "[" + body + "]"
				}
				h, _ := p18Routes(t, p18Origin(), p18Call{script, tc.reply}, p18Call{script, ports.ExecResult{Stdout: body}})
				var got struct{ Error, Message string }
				p18Get(t, h, path, http.StatusBadGateway, &got)
				if got.Error != "upstream" || !strings.Contains(got.Message, tc.hint) {
					t.Fatalf("GitHub error = %+v, want upstream with %q", got, tc.hint)
				}
				var recovered struct {
					Repo   string
					Issue  struct{ Number int }
					Issues []struct{ Number int }
				}
				p18Get(t, h, path, http.StatusOK, &recovered)
				numbers := make([]int, 0, 1)
				if endpoint == "detail" {
					numbers = append(numbers, recovered.Issue.Number)
				}
				for _, issue := range recovered.Issues {
					numbers = append(numbers, issue.Number)
				}
				if recovered.Repo != "fixture-owner/parent" || !slices.Equal(numbers, []int{7}) {
					t.Fatalf("recovered issue response = %+v", recovered)
				}
			})
		}
	}
}
