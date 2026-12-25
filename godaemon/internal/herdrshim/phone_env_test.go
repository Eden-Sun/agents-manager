package herdrshim

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAChildNeverInheritsTheVoiceLoginOrTheCallAudio(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("herdr shim uses POSIX shell")
	}
	root := t.TempDir()
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/pane-authorize"):
			_, _ = w.Write([]byte(`{"allowed":true,"pane_id":"p1"}`))
		case strings.HasSuffix(r.URL.Path, "/relay/spawn/begin"):
			_, _ = w.Write([]byte(`{"permit_id":"permit-1","spawn_id":"spawn-1","child_token":"child-1"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer stub.Close()
	calls, fake, shim := filepath.Join(root, "calls"), filepath.Join(root, "herdr"), filepath.Join(root, "herdr.sh")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + calls + "\"\ncase \"$*\" in *\"pane split\"*|*\"agent get\"*) printf '{\"pane_id\":\"p1\"}\\n';; *\"pane get\"*) printf '{}\\n';; esac\nexit 0\n"
	for path, body := range map[string]string{fake: script, shim: HerdrShim()} {
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"pane", "split", "--pane", "p0"},
		{"agent", "start", "parent-kid", "--kind", "claude", "--pane", "p1"},
	} {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", append([]string{shim}, args...)...)
		cmd.Env = []string{
			"PATH=/usr/bin:/bin", "HOME=" + root, "AM_BOT_ID=fakebot", "AM_BOT_TOKEN=faketoken", "AM_AGENT_NAME=parent", "AM_KIND=claude",
			"AM_DAEMON_URL=" + stub.URL, "AM_REAL_HERDR=" + fake, "HERDR_PANE_ID=p0", "CLAUDE_CONFIG_DIR=" + root + "/.claude-own",
			"CLAUDE_SECURESTORAGE_CONFIG_DIR=/voice-login", "ALSA_CONFIG_PATH=/call-audio",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); !strings.Contains(got, ".claude-own") || strings.Contains(got, "voice-login") || strings.Contains(got, "call-audio") {
		t.Fatalf("%s", got)
	}
}
