package herdrshim

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type shim2844 struct {
	root      string
	shim      string
	fakeHerdr string
	calls     string
	tmpDir    string
	stub      *httptest.Server
	mu        sync.Mutex
	paths     []string
}

func setupShim2844(t *testing.T) *shim2844 {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("herdr shim uses POSIX shell")
	}
	root := t.TempDir()
	tmpDir := filepath.Join(root, "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := &shim2844{root: root, tmpDir: tmpDir, calls: filepath.Join(root, "calls")}
	s.stub = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/pane-authorize"):
			_, _ = w.Write([]byte(`{"allowed":true,"pane_id":"p1"}`))
		case strings.HasSuffix(r.URL.Path, "/relay/spawn/begin"):
			_, _ = w.Write([]byte(`{"permit_id":"permit-1","spawn_id":"spawn-1","child_token":"child-1"}`))
		case strings.Contains(r.URL.Path, "/api/relay/resolve"):
			_, _ = w.Write([]byte(`{"to_bot_id":"target1","cluster":""}`))
		case strings.Contains(r.URL.Path, "/api/bots/"):
			_, _ = w.Write([]byte(`{"turn_id":"t1","message_id":"m1","delivery":"d1"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(s.stub.Close)
	s.fakeHerdr = filepath.Join(root, "herdr")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> \"" + s.calls + "\"\n" +
		"case \"$*\" in\n" +
		"  *\"agent start\"*) if [ \"${AM_FAKE_START_FAIL:-}\" = \"1\" ]; then echo start-failed >&2; exit 3; fi ;;\n" +
		"  *\"pane get\"*) printf '{}\\n' ;;\n" +
		"  *\"agent get\"*) [ -z \"${AM_FAKE_NO_AGENT:-}\" ] || exit 1; printf '{\"pane_id\":\"p1\"}\\n' ;;\n" +
		"esac\n" +
		"exit 0\n"
	if err := os.WriteFile(s.fakeHerdr, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	s.shim = filepath.Join(root, "herdr.sh")
	if err := os.WriteFile(s.shim, []byte(HerdrShim()), 0o700); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *shim2844) baseEnv() []string {
	return []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + s.root,
		"TMPDIR=" + s.tmpDir,
		"AM_REAL_HERDR=" + s.fakeHerdr,
		"HERDR_PANE_ID=p0",
	}
}

func (s *shim2844) run(t *testing.T, env []string, args ...string) (string, string, error) {
	t.Helper()
	if err := os.Remove(s.calls); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "/bin/sh", append([]string{s.shim}, args...)...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	data, _ := os.ReadFile(s.calls)
	return string(out), string(data), err
}

func TestHerdrShimDaemonBaseStripsTrailingSlash(t *testing.T) {
	s := setupShim2844(t)
	env := append(s.baseEnv(),
		"AM_BOT_ID=fakebot",
		"AM_BOT_TOKEN=faketoken",
		"AM_AGENT_NAME=parent",
		"AM_DAEMON_URL="+s.stub.URL+"/",
	)
	out, _, err := s.run(t, env, "agent", "prompt", "bot:target1", "hello")
	if err != nil {
		t.Fatalf("agent prompt with trailing-slash daemon url failed: %v\n%s", err, out)
	}
	s.mu.Lock()
	paths := append([]string(nil), s.paths...)
	s.mu.Unlock()
	want := []string{"/api/relay/resolve", "/api/bots/target1/prompt"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("daemon paths = %v, want %v", paths, want)
	}
}

func TestHerdrShimPlainPromptQueuedPrintsHint(t *testing.T) {
	s := setupShim2844(t)
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/api/relay/resolve"):
			target := r.URL.Query().Get("target")
			id := strings.TrimPrefix(target, "bot:")
			_, _ = w.Write([]byte(`{"to_bot_id":"` + id + `","cluster":""}`))
		case strings.Contains(r.URL.Path, "/api/bots/q1/prompt"):
			_, _ = w.Write([]byte(`{"turn_id":"t1","message_id":"m1","delivery":"queued"}`))
		case strings.Contains(r.URL.Path, "/api/bots/"):
			_, _ = w.Write([]byte(`{"turn_id":"t1","message_id":"m1","delivery":"ok"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer stub.Close()
	env := append(s.baseEnv(),
		"AM_BOT_ID=fakebot",
		"AM_BOT_TOKEN=faketoken",
		"AM_AGENT_NAME=parent",
		"AM_DAEMON_URL="+stub.URL,
	)
	out, _, err := s.run(t, env, "agent", "prompt", "bot:q1", "hello")
	if err != nil {
		t.Fatalf("queued plain prompt failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "--expect-result") {
		t.Fatalf("queued plain prompt must hint about --expect-result:\n%s", out)
	}
	out, _, err = s.run(t, env, "agent", "prompt", "bot:ok1", "hello")
	if err != nil {
		t.Fatalf("delivered plain prompt failed: %v\n%s", err, out)
	}
	if strings.Contains(out, "--expect-result") {
		t.Fatalf("delivered plain prompt must not hint:\n%s", out)
	}
}

func TestHerdrShimAgentStartNameSkipsUnknownFlagValue(t *testing.T) {
	s := setupShim2844(t)
	env := append(s.baseEnv(),
		"AM_BOT_ID=fakebot",
		"AM_BOT_TOKEN=faketoken",
		"AM_AGENT_NAME=parent",
		"AM_KIND=claude",
		"AM_DAEMON_URL="+s.stub.URL,
	)
	out, calls, err := s.run(t, env, "agent", "start", "--future-flag", "future-value", "review", "--kind", "claude", "--pane", "p1")
	if err != nil {
		t.Fatalf("agent start with unknown flag before name failed: %v\n%s\ncalls:\n%s", err, out, calls)
	}
	if !strings.Contains(calls, "agent start --future-flag future-value parent-review --kind claude --pane p1") {
		t.Fatalf("name must be parent-review, calls:\n%s", calls)
	}
	if strings.Contains(calls, "parent-future-value") {
		t.Fatalf("flag value must not be treated as the child name, calls:\n%s", calls)
	}
	out, calls, err = s.run(t, env, "agent", "start", "--kind=claude", "review", "--pane", "p1")
	if err != nil {
		t.Fatalf("agent start with --kind= form failed: %v\n%s\ncalls:\n%s", err, out, calls)
	}
	if !strings.Contains(calls, "--kind=claude parent-review --pane p1") {
		t.Fatalf("name after --kind= form must be parent-review, calls:\n%s", calls)
	}
}

func TestHerdrShimAgentStartFailureKeepsFreshEnvFileAndRefusesPlaintext(t *testing.T) {
	s := setupShim2844(t)
	managedEnv := append(s.baseEnv(),
		"AM_BOT_ID=fakebot",
		"AM_BOT_TOKEN=faketoken",
		"AM_AGENT_NAME=parent",
		"AM_KIND=claude",
		"AM_DAEMON_URL="+s.stub.URL,
		"AM_FAKE_START_FAIL=1",
	)
	out, calls, err := s.run(t, managedEnv, "agent", "start", "review", "--kind", "claude", "--pane", "p1")
	if err == nil {
		t.Fatalf("failing agent start must return an error, calls:\n%s", calls)
	}
	leftover, _ := filepath.Glob(filepath.Join(s.tmpDir, "am-env.*"))
	if len(leftover) != 1 {
		t.Fatalf("failed start must keep its fresh env file for a slow pane, got %v\nout:\n%s\ncalls:\n%s", leftover, out, calls)
	}

	missingTmp := filepath.Join(s.root, "missing-tmp")
	env := append(s.baseEnv(),
		"TMPDIR="+missingTmp,
		"AM_BOT_TOKEN=faketoken",
		"AM_AGENT_NAME=parent",
		"AM_KIND=claude",
	)
	out, calls, err = s.run(t, env, "agent", "start", "review", "--kind", "claude", "--pane", "p1")
	if err == nil {
		t.Fatalf("start without a writable env file must be refused, calls:\n%s", calls)
	}
	if strings.Contains(calls, "faketoken") {
		t.Fatalf("token must not be typed into the pane, calls:\n%s", calls)
	}
	if strings.Contains(calls, "agent start") {
		t.Fatalf("refused start must not reach agent start, calls:\n%s\nout:\n%s", calls, out)
	}
}

func TestHerdrShimAgentStartSweepsStaleEnvFiles(t *testing.T) {
	s := setupShim2844(t)
	old := time.Now().Add(-2 * time.Hour)
	writeAged := func(path string, atimeMod time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, atimeMod, atimeMod); err != nil {
			t.Fatal(err)
		}
	}
	stale := filepath.Join(s.tmpDir, "am-env.old123")
	writeAged(stale, old)
	fresh := filepath.Join(s.tmpDir, "am-env.fresh123")
	writeAged(fresh, time.Now())
	other := filepath.Join(s.tmpDir, "other-old")
	writeAged(other, old)
	target := filepath.Join(s.root, "link-target")
	writeAged(target, old)
	link := filepath.Join(s.tmpDir, "am-env.link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	env := append(s.baseEnv(),
		"AM_BOT_ID=fakebot",
		"AM_BOT_TOKEN=faketoken",
		"AM_AGENT_NAME=parent",
		"AM_KIND=claude",
		"AM_DAEMON_URL="+s.stub.URL,
	)
	out, calls, err := s.run(t, env, "agent", "start", "review", "--kind", "claude", "--pane", "p1")
	if err != nil {
		t.Fatalf("agent start must succeed despite stale sweep: %v\n%s\ncalls:\n%s", err, out, calls)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale env file must be swept before the next start, lstat err=%v", err)
	}
	for _, keep := range []string{fresh, other, target} {
		if _, err := os.Lstat(keep); err != nil {
			t.Fatalf("file %s must be kept: %v", keep, err)
		}
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("symlink must be kept: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("am-env.link must remain a symlink, mode=%v", info.Mode())
	}
}

func TestHerdrShimAgentStartSweepsStaleEnvFilesThroughSymlinkedTmpdir(t *testing.T) {
	s := setupShim2844(t)
	realDir := filepath.Join(s.root, "real-tmp")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(realDir, "am-env.old123")
	if err := os.WriteFile(stale, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	aged := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, aged, aged); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(s.root, "tmp-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	env := append(s.baseEnv(),
		"TMPDIR="+linkDir,
		"AM_BOT_ID=fakebot",
		"AM_BOT_TOKEN=faketoken",
		"AM_AGENT_NAME=parent",
		"AM_KIND=claude",
		"AM_DAEMON_URL="+s.stub.URL,
	)
	out, calls, err := s.run(t, env, "agent", "start", "review", "--kind", "claude", "--pane", "p1")
	if err != nil {
		t.Fatalf("agent start through symlinked TMPDIR failed: %v\n%s\ncalls:\n%s", err, out, calls)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale env file must be swept through a symlinked TMPDIR, lstat err=%v", err)
	}
}
