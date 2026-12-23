package projgit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type p3Authority struct{ *portstest.FakeHostAuthority }

func (p3Authority) PortMode() ports.Mode { return ports.ModeLive }

type p3HostExec struct {
	ports.HostExecPort
	run func(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error)
}

func (p3HostExec) PortMode() ports.Mode { return ports.ModeLive }

func (e p3HostExec) Exec(ctx context.Context, f ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	return e.run(ctx, f, cmd, stdin)
}

func TestRemoteGitSummaryHonorsTheExitMarkerAndDistinguishesTransportFailures(t *testing.T) {
	const (
		host   = "fixture-remote"
		target = "fixture-target"
		status = "# branch.oid abc\n# branch.head main\n"
	)
	main := "main"
	for _, tc := range []struct {
		name    string
		out     ports.ExecResult
		err     error
		stale   bool
		want    Summary
		message string
	}{
		{name: "CleanRepositoryMakesOneCall", out: ports.ExecResult{Stdout: status + "\n__am_rc=0\n"}, want: Summary{Git: true, Branch: &main}},
		{name: "OnlyTheLastMarkerCounts", out: ports.ExecResult{Stdout: status + "__am_rc=9\n\n__am_rc=0\n"}, want: Summary{Git: true, Branch: &main}},
		{name: "NonzeroGitExitIsNotAnSSHFailure", out: ports.ExecResult{Stdout: status + "\n__am_rc=128\n"}},
		{name: "NoMarkerDoesNotInventSuccess", out: ports.ExecResult{Stdout: status}},
		{name: "SSHFailureWinsOverAnApparentSuccess", out: ports.ExecResult{ExitCode: 255, Stdout: status + "\n__am_rc=0\n", Stderr: "connection refused"}, message: "connection refused"},
		{name: "DeadlineIsAnUpstreamError", err: context.DeadlineExceeded, message: "timed out after 60s"},
		{name: "StaleFenceIsAnUpstreamError", stale: true, message: "stale host fence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, conn := testdb.Fresh(t, "INSERT INTO projects (id,path,label,host,created_at) VALUES ('p','/fixture/project checkout','fixture','fixture-remote','2026-12-01T00:00:00Z');")
			fences := portstest.NewCallLog()
			a := p3Authority{portstest.NewFakeHostAuthority(fences)}
			a.SetLive(host, 41)
			cfg := hosts.HostCfg{SSH: target}
			resolveCalls := 0
			stalePort := hostexec.New(hostexec.Config{
				SSHBinary: filepath.Join(t.TempDir(), "unavailable-ssh"),
				Resolve: func(id ports.HostID) (hostexec.HostEntry, bool) {
					resolveCalls++
					if id != host {
						t.Fatalf("host resolution = %q", id)
					}
					return hostexec.HostEntry{Cfg: cfg, Generation: 42}, true
				},
			})
			execCalls := 0
			e := p3HostExec{run: func(ctx context.Context, f ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
				execCalls++
				budget, ok := ports.ExecBudget(ctx)
				if f.HostID != host || f.Generation != 41 || !ok || budget != 60*time.Second || stdin != nil {
					t.Fatalf("exec fence = %+v, budget = %v/%v, stdin = %q", f, budget, ok, stdin)
				}
				want := "git -C '/fixture/project checkout' 'status' '--porcelain=v2' '--branch'\n) 2>&1; printf '\\n__am_rc=%s\\n' \"$?\""
				if !strings.HasSuffix(cmd, want) {
					t.Fatalf("remote git script = %q, want suffix %q", cmd, want)
				}
				if tc.stale {
					return stalePort.Exec(ctx, f, cmd, stdin)
				}
				return tc.out, tc.err
			}}
			service, err := New(Deps{DB: conn, Auth: a, Exec: e, Remote: func(id ports.HostID) (hosts.HostCfg, bool) { return cfg, id == host }})
			if err != nil {
				t.Fatal(err)
			}
			Configure(service)
			t.Cleanup(Reset)
			const token = "fixture-projgit"
			unhandled := depstest.Live(t, deps.Deps{DB: conn, DataDir: root, UIToken: auth.Fixed(token)})
			req := httptest.NewRequest(http.MethodGet, "/api/projects/p/git", nil)
			req.Header.Set("X-AM-Token", token)
			w := httptest.NewRecorder()
			routes.Handler(http.NotFoundHandler()).ServeHTTP(w, req)
			if tc.message != "" {
				var got struct{ Error, Message string }
				err := json.Unmarshal(w.Body.Bytes(), &got)
				if w.Code != http.StatusBadGateway || err != nil || got.Error != "upstream" || !strings.Contains(got.Message, tc.message) {
					t.Errorf("git status = %d, body = %s, want upstream 502 with %q", w.Code, w.Body, tc.message)
				}
			} else {
				var got Summary
				err := json.Unmarshal(w.Body.Bytes(), &got)
				if w.Code != http.StatusOK || err != nil || !reflect.DeepEqual(got, tc.want) {
					t.Errorf("git status = %d, body = %s, want %+v", w.Code, w.Body, tc.want)
				}
			}
			if seen := unhandled.Seen(); len(seen) != 0 {
				t.Errorf("remote git reached no Go handler: %v", seen)
			}
			if execCalls != 1 || len(fences.Snapshot()) != 1 || (resolveCalls == 1) != tc.stale || resolveCalls > 1 {
				t.Errorf("exec calls = %d, authority calls = %+v, fence resolver calls = %d", execCalls, fences.Snapshot(), resolveCalls)
			}
		})
	}
}
