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
		"  *\"agent get\"*) printf '{\"pane_id\":\"p1\"}\\n' ;;\n" +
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

