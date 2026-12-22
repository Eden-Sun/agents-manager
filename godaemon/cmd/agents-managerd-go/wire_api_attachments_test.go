//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/attachsweep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

type attachmentTestExec struct {
	ports.HostExecPort
	fences   []ports.HostFence
	current  func(context.Context, ports.HostID) (*ports.HostFence, error)
	afterPut func() error
}

func (*attachmentTestExec) PortMode() ports.Mode { return ports.ModeLive }

func (e *attachmentTestExec) Exec(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (ports.ExecResult, error) {
	e.fences = append(e.fences, fence)
	current, err := e.current(ctx, fence.HostID)
	if err != nil {
		return ports.ExecResult{}, err
	}
	if current == nil || current.Generation != fence.Generation {
		return ports.ExecResult{}, ports.NewPortError(ports.PortConflict, "stale host fence")
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Stdin = bytes.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return ports.ExecResult{ExitCode: exit.ExitCode(), Stderr: string(out)}, nil
		}
		return ports.ExecResult{}, err
	}
	if stdin != nil && e.afterPut != nil {
		return ports.ExecResult{}, e.afterPut()
	}
	return ports.ExecResult{Stdout: string(out)}, nil
}

func liveAttachmentTestCore(t *testing.T) (*core, *attachmentTestExec) {
	t.Helper()
	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(releaseRouteRuntimes)
	c.rt = newRuntimeSet(c)
	out := &modeTestSideEffects{}
	c.outbound.http, c.outbound.ssh, c.outbound.push, c.outbound.stdio = out, out, out, out
	c.outbound.deployGit, c.outbound.deployActions = out, out
	log := portstest.NewCallLog()
	files := &attachmentTestExec{
		HostExecPort: portstest.NewFakeHostExecPort(log),
		current: func(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
			return c.hosts.auth.CurrentFence(ctx, host)
		},
	}
	c.rt.HostExec = files
	c.rt.HerdrPort = modeTestHerdr{portstest.NewFakeHerdrPort(log)}
	c.rt.PaneProbe = modeTestPaneProbe{portstest.NewFakePaneProbe()}
	closeMaintenanceOnCleanup(t, c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
	c.hosts.auth.Apply([]hosts.HostCfg{{Name: "far", SSH: "fake"}})
	t.Cleanup(func() {
		if out.count.Load() != 0 {
			t.Errorf("unrelated outbound calls = %d", out.count.Load())
		}
	})
	return c, files
}

func attachmentTestRequest(t *testing.T, c *core) func(string, string, string) *httptest.ResponseRecorder {
	t.Helper()
	t.Setenv(deps.P2GroupsEnv, "core,misc")
	const token = "attachment-test"
	deps.Configure(deps.Deps{
		DB: c.conn, DataDir: c.shadowRoot, UIToken: auth.Fixed(token), Standalone: true,
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected upstream call: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadGateway)
		}),
	})
	t.Cleanup(deps.Reset)
	h := routes.Handler(http.NotFoundHandler())
	return func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
		req.Header.Set("X-AM-Token", token)
		req.Header.Set("Content-Type", "text/plain")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		return res
	}
}

func attachmentTestBot(t *testing.T, c *core, id, project, host string) {
	t.Helper()
	ctx := t.Context()
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, "INSERT INTO projects(id,path,label,host,created_at) VALUES(?,?,?,?,?)", id, project, id, host, "t"); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES(?,?,?,'claude',?,'t')", id, id, id, "token-"+id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func attachmentTestFile(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || string(b) != want {
		t.Fatalf("read %s: %q, %v; want %q", path, b, err, want)
	}
}

func attachmentTestMissing(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: want absent, got %v", path, err)
		}
	}
}

func TestLiveAttachmentWiringUploadsReadsAndSweepsLocalAndRemote(t *testing.T) {
	c, exec := liveAttachmentTestCore(t)
	request := attachmentTestRequest(t, c)
	var paths []string
	for _, host := range []string{"local", "far"} {
		project := t.TempDir()
		attachmentTestBot(t, c, host, project, host)
		res := request(http.MethodPost, "/api/bots/"+host+"/attachments?name=probe.txt", "attachment bytes")
		var a struct {
			ID, Path string
		}
		if err := json.Unmarshal(res.Body.Bytes(), &a); res.Code != http.StatusOK || err != nil || a.ID == "" {
			t.Fatalf("upload on %s: %d %s", host, res.Code, res.Body)
		}
		dir := filepath.Join(project, ".agents-manager", "attachments")
		agent := filepath.Join(dir, a.ID+"-probe.txt")
		if a.Path != agent {
			t.Fatalf("agent path = %q, want %q", a.Path, agent)
		}
		attachmentTestFile(t, agent, "attachment bytes")
		attachmentTestFile(t, filepath.Join(dir, ".gitignore"), "*\n")
		paths = append(paths, agent)
		var copy, state string
		if err := c.conn.QueryRow("SELECT local_path, state FROM attachments WHERE id = ?", a.ID).Scan(&copy, &state); err != nil || state != "ready" {
			t.Fatalf("ready row: %q %v", state, err)
		}
		if host == "local" {
			if copy != agent || len(exec.fences) != 0 {
				t.Fatalf("local copy %q, remote calls %v", copy, exec.fences)
			}
		} else {
			want := filepath.Join(c.shadowRoot, "attachments", host, filepath.Base(agent))
			if copy != want || len(exec.fences) != 1 {
				t.Fatalf("remote copy %q, calls %v", copy, exec.fences)
			}
			attachmentTestFile(t, copy, "attachment bytes")
			paths = append(paths, copy)
		}
		res = request(http.MethodGet, "/api/attachments/"+a.ID, "")
		if res.Code != http.StatusOK || res.Body.String() != "attachment bytes" {
			t.Fatalf("read %s: %d %s", host, res.Code, res.Body)
		}
	}
	if _, err := c.conn.Exec("UPDATE attachments SET created_at='2000-01-01T00:00:00.000Z'"); err != nil {
		t.Fatal(err)
	}
	if n := attachsweep.SweepUnreferenced(t.Context(), c.lcRun.run.Base.AttachDeps(), attachsweep.UnreferencedKeepSecs); n != 2 {
		t.Fatalf("swept %d attachments, want 2", n)
	}
	attachmentTestMissing(t, paths...)
	if len(exec.fences) != 2 || exec.fences[0] != exec.fences[1] {
		t.Fatalf("upload and sweep fences: %v", exec.fences)
	}
}

func TestLiveAttachmentWiringCleansFailedRemoteTransfersOnTheCapturedFence(t *testing.T) {
	for _, repoint := range []bool{false, true} {
		t.Run(map[bool]string{false: "same_host", true: "repointed_host"}[repoint], func(t *testing.T) {
			c, exec := liveAttachmentTestCore(t)
			request := attachmentTestRequest(t, c)
			attachmentTestBot(t, c, "b1", t.TempDir(), "far")
			exec.afterPut = func() error {
				if repoint {
					c.hosts.auth.Apply([]hosts.HostCfg{{Name: "far", SSH: "replacement"}})
				}
				return errors.New("fake lost transfer acknowledgment")
			}
			res := request(http.MethodPost, "/api/bots/b1/attachments?name=probe.txt", "in flight")
			if res.Code != http.StatusBadGateway {
				t.Fatalf("upload: %d %s", res.Code, res.Body)
			}
			var copy, agent, state string
			if err := c.conn.QueryRow("SELECT local_path, agent_path, state FROM attachments WHERE bot_id='b1'").Scan(&copy, &agent, &state); err != nil || state != "failed" {
				t.Fatalf("failed row: %q %v", state, err)
			}
			attachmentTestMissing(t, copy)
			if len(exec.fences) != 2 || exec.fences[0] != exec.fences[1] {
				t.Fatalf("cleanup lost the original fence: %v", exec.fences)
			}
			if repoint {
				attachmentTestFile(t, agent, "in flight")
			} else {
				attachmentTestMissing(t, agent)
			}
		})
	}
}

func TestLiveAttachmentWiringRefusesSymlinkedMetadata(t *testing.T) {
	for _, host := range []string{"local", "far"} {
		t.Run(host, func(t *testing.T) {
			c, _ := liveAttachmentTestCore(t)
			request := attachmentTestRequest(t, c)
			project, outside := t.TempDir(), t.TempDir()
			if err := os.Symlink(outside, filepath.Join(project, ".agents-manager")); err != nil {
				t.Fatal(err)
			}
			attachmentTestBot(t, c, "b1", project, host)
			res := request(http.MethodPost, "/api/bots/b1/attachments?name=probe.txt", "payload")
			if res.Code != http.StatusBadGateway {
				t.Fatalf("upload: %d %s", res.Code, res.Body)
			}
			attachmentTestMissing(t, filepath.Join(outside, "attachments"))
		})
	}
}

func TestAttachmentWiringRejectsMismatchedPortsAndKeepsShadowOffline(t *testing.T) {
	c := shadowCore(t, nil)
	request := attachmentTestRequest(t, c)
	farProject := t.TempDir()
	attachmentTestBot(t, c, "remote", farProject, "far")
	c.hosts.auth.Apply([]hosts.HostCfg{{Name: "far", SSH: "fake"}})
	before := c.deny.Calls()
	res := request(http.MethodPost, "/api/bots/remote/attachments", "shadow")
	if res.Code == http.StatusOK || c.deny.Calls() != before {
		t.Fatalf("shadow remote: %d %s, denied calls %d", res.Code, res.Body, c.deny.Calls()-before)
	}
	attachmentTestMissing(t, filepath.Join(farProject, ".agents-manager"))
	localProject := t.TempDir()
	attachmentTestBot(t, c, "near", localProject, "local")
	rt := c.api.runtime
	rt.Mode = ports.ModeLive
	if err := apicore.Configure(rt); err != nil {
		t.Fatal(err)
	}
	res = request(http.MethodPost, "/api/bots/near/attachments", "mismatch")
	if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), `"what":"attachments"`) {
		t.Fatalf("wrong mode: %d %s", res.Code, res.Body)
	}
	attachmentTestMissing(t, filepath.Join(localProject, ".agents-manager"), filepath.Join(c.shadowRoot, "attachfs"))
}

func TestLiveAttachmentWiringRejectsReplayRemoteExecBeforeWriting(t *testing.T) {
	c, _ := liveAttachmentTestCore(t)
	c.rt.HostExec = c.deny
	if err := wireAPI(c); err != nil {
		t.Fatal(err)
	}
	request := attachmentTestRequest(t, c)
	project := t.TempDir()
	attachmentTestBot(t, c, "remote", project, "far")
	before := c.deny.Calls()
	res := request(http.MethodPost, "/api/bots/remote/attachments", "payload")
	if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), `"what":"attachments_remote_host"`) || c.deny.Calls() != before {
		t.Fatalf("replay host exec: %d %s, denied calls %d", res.Code, res.Body, c.deny.Calls()-before)
	}
	attachmentTestMissing(t, filepath.Join(project, ".agents-manager"), filepath.Join(c.opts.dataDir, "attachments"))
}
