//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

type failingAttachExec struct {
	ports.HostExecPort
	failWrite bool
	execs     []string
	writes    []string
}

func (f *failingAttachExec) PortMode() ports.Mode { return ports.ModeLive }

func (f *failingAttachExec) Exec(_ context.Context, fence ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	f.execs = append(f.execs, fence.HostID+":"+cmd)
	return ports.ExecResult{}, nil
}

func (f *failingAttachExec) WritePrivateFile(_ context.Context, fence ports.HostFence, path string, _ []byte, _ os.FileMode) error {
	f.writes = append(f.writes, fence.HostID+":"+path)
	if f.failWrite {
		return errors.New("ssh put failed")
	}
	return nil
}

func uploadAttachReq(t *testing.T, handler http.Handler, botID, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/bots/"+botID+"/attachments?filename="+url.QueryEscape(filename), bytes.NewReader(data))
	req.Header.Set("X-AM-Token", "attach-tok")
	req.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func setupAttachCore(t *testing.T, c *core, projDir, remoteDir string) http.Handler {
	t.Helper()
	if cfg, err := c.hosts.cfg.Get(); err == nil {
		c.hosts.auth.Apply(hostwire.HostCfgs(cfg.Hosts))
	}
	wireExec(t, c, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-loc',?,'loc','local','t')", projDir)
	wireExec(t, c, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b-loc','p-loc','b-loc','claude','t1','t')")
	if remoteDir != "" {
		wireExec(t, c, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-rem',?,'rem','gpu','t')", remoteDir)
		wireExec(t, c, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b-rem','p-rem','b-rem','claude','t2','t')")
	}
	deps.Configure(deps.Deps{
		DB:         c.conn,
		UIToken:    auth.Fixed("attach-tok"),
		Standalone: true,
		Upstream:   http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
	})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "core")
	return routes.Handler(http.NotFoundHandler())
}

func TestLiveAttachmentUploadWritesProjectSafelyAndShadowTouchesZero(t *testing.T) {
	c := liveProjectsCore(t, "[server]\nlisten = '127.0.0.1:9'\n[[hosts]]\nname = \"gpu\"\nssh = \"gpu\"\n")
	projDir := t.TempDir()
	handler := setupAttachCore(t, c, projDir, "/remote/proj")

	w := uploadAttachReq(t, handler, "b-loc", "note.txt", []byte("hello-live"))
	if w.Code != http.StatusOK {
		t.Fatalf("live local upload = %d %s", w.Code, w.Body)
	}
	var resp struct {
		ID   string `json:"id"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(resp.Path); err != nil || string(got) != "hello-live" {
		t.Fatalf("uploaded file %q = %q, %v", resp.Path, got, err)
	}
	giPath := filepath.Join(projDir, ".agents-manager", "attachments", ".gitignore")
	if got, err := os.ReadFile(giPath); err != nil || string(got) != "*\n" {
		t.Fatalf(".gitignore = %q, %v", got, err)
	}

	if err := os.WriteFile(giPath, []byte("keep-custom\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if w2 := uploadAttachReq(t, handler, "b-loc", "second.txt", []byte("two")); w2.Code != http.StatusOK {
		t.Fatalf("second upload = %d %s", w2.Code, w2.Body)
	}
	if got, err := os.ReadFile(giPath); err != nil || string(got) != "keep-custom\n" {
		t.Fatalf("existing .gitignore overwritten: %q, %v", got, err)
	}

	outside := t.TempDir()
	symProj := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(symProj, ".agents-manager")); err != nil {
		t.Fatal(err)
	}
	wireExec(t, c, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-sym',?,'sym','local','t')", symProj)
	wireExec(t, c, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b-sym','p-sym','b-sym','claude','t3','t')")
	if wSym := uploadAttachReq(t, handler, "b-sym", "bad.txt", []byte("no")); wSym.Code == http.StatusOK {
		t.Fatalf("symlinked .agents-manager must fail, got %d %s", wSym.Code, wSym.Body)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("wrote into symlink target: entries=%v err=%v", entries, err)
	}

	danglingProj := t.TempDir()
	danglingDir := filepath.Join(danglingProj, ".agents-manager", "attachments")
	if err := os.MkdirAll(danglingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideGI := filepath.Join(outside, "dangling-gi")
	if err := os.Symlink(outsideGI, filepath.Join(danglingDir, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	wireExec(t, c, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-gi',?,'gi','local','t')", danglingProj)
	wireExec(t, c, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b-gi','p-gi','b-gi','claude','t4','t')")
	if wGI := uploadAttachReq(t, handler, "b-gi", "ok.txt", []byte("safe")); wGI.Code != http.StatusOK {
		t.Fatalf("upload with symlinked .gitignore = %d %s", wGI.Code, wGI.Body)
	}
	if _, err := os.Stat(outsideGI); !os.IsNotExist(err) {
		t.Fatalf("dangling .gitignore symlink created outside file: %v", err)
	}

	fe := &failingAttachExec{HostExecPort: c.rt.HostExec}
	c.rt.HostExec = fe
	if wRem := uploadAttachReq(t, handler, "b-rem", "r.txt", []byte("remote-ok")); wRem.Code != http.StatusOK {
		t.Fatalf("live remote upload = %d %s", wRem.Code, wRem.Body)
	}
	if len(fe.execs) != 1 || !strings.Contains(fe.execs[0], "mkdir -p") || len(fe.writes) != 1 || !strings.HasPrefix(fe.writes[0], "gpu:/remote/proj/.agents-manager/attachments/") {
		t.Fatalf("unexpected remote execs=%v writes=%v", fe.execs, fe.writes)
	}

	fe.failWrite = true
	fe.execs = nil
	if wFail := uploadAttachReq(t, handler, "b-rem", "fail.txt", []byte("remote-fail")); wFail.Code == http.StatusOK {
		t.Fatalf("failing remote put must fail, got %d %s", wFail.Code, wFail.Body)
	}
	attDir := filepath.Join(c.shadowRoot, "attachments", "b-rem")
	remLeft, err := os.ReadDir(attDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(remLeft) != 1 {
		t.Fatalf("failed remote upload leaked local copy: %v", remLeft)
	}
	if len(fe.execs) != 2 || !strings.Contains(fe.execs[1], "rm -f") {
		t.Fatalf("expected cleanup rm -f, got execs=%v", fe.execs)
	}

	sc := shadowCore(t, nil)
	sLog := portstest.NewCallLog()
	sc.rt.HostExec = modeTestHostExec{portstest.NewFakeHostExecPort(sLog)}
	sProj := t.TempDir()
	sHandler := setupAttachCore(t, sc, sProj, "")
	if wSh := uploadAttachReq(t, sHandler, "b-loc", "sh.txt", []byte("shadow")); wSh.Code != http.StatusOK {
		t.Fatalf("shadow upload = %d %s", wSh.Code, wSh.Body)
	}
	if _, err := os.Stat(filepath.Join(sProj, ".agents-manager")); !os.IsNotExist(err) {
		t.Fatalf("shadow mode touched real project dir: %v", err)
	}
	if calls := sLog.Snapshot(); len(calls) != 0 {
		t.Fatalf("shadow mode made outbound calls: %d", len(calls))
	}
}
