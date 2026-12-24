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

func TestHerdrShimAgentStartRetriesWhilePaneIsBusy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("herdr shim uses POSIX shell")
	}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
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
	root := t.TempDir()
	tmpDir := filepath.Join(root, "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(root, "calls")
	busy := filepath.Join(root, "busy")
	errFile := filepath.Join(root, "starterr")
	fakeHerdr := filepath.Join(root, "herdr")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "` + calls + `"
case "$*" in
*"agent start"*)
    n=$(cat "` + busy + `")
    if [ "$n" -gt 0 ]; then
        echo $((n - 1)) > "` + busy + `"
        printf '{"error":{"code":"agent_pane_busy","message":"pane p1 is not an available shell"},"id":"cli:agent:start"}\n' >&2
        exit 1
    fi
    if [ -s "` + errFile + `" ]; then cat "` + errFile + `" >&2; exit 1; fi
    printf '{"result":{"agent":"parent-kid"}}\n'
    ;;
*"agent get"*) printf '{"pane_id":"p1"}\n' ;;
*"pane get"*) printf '{}\n' ;;
esac
exit 0
`
	if err := os.WriteFile(fakeHerdr, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(root, "herdr.sh")
	if err := os.WriteFile(shim, []byte(HerdrShim()), 0o700); err != nil {
		t.Fatal(err)
	}
	type result struct {
		out, calls string
		err        error
	}
	run := func(busyCount, startErr string) result {
		t.Helper()
		_ = os.Remove(calls)
		if err := os.WriteFile(busy, []byte(busyCount+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(errFile, []byte(startErr), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "/bin/sh", shim, "agent", "start", "parent-kid", "--kind", "codex", "--pane", "p1")
		cmd.Env = []string{
			"PATH=/usr/bin:/bin",
			"HOME=" + root,
			"TMPDIR=" + tmpDir,
			"AM_BOT_ID=fakebot",
			"AM_BOT_TOKEN=faketoken",
			"AM_AGENT_NAME=parent",
			"AM_KIND=codex",
			"AM_DAEMON_URL=" + stub.URL,
			"AM_REAL_HERDR=" + fakeHerdr,
			"AM_START_BUSY_SLEEP=0",
			"HERDR_PANE_ID=p0",
		}
		out, err := cmd.CombinedOutput()
		data, _ := os.ReadFile(calls)
		leftovers, _ := filepath.Glob(filepath.Join(tmpDir, "am-start-err.*"))
		if len(leftovers) != 0 {
			t.Fatalf("stderr capture files must be removed: %v", leftovers)
		}
		return result{out: string(out), calls: string(data), err: err}
	}
	starts := func(r result) int { return strings.Count(r.calls, "agent start") }

	ok := run("3", "")
	if ok.err != nil {
		t.Fatalf("busy then free must succeed: %v\n%s\ncalls:\n%s", ok.err, ok.out, ok.calls)
	}
	if starts(ok) != 4 {
		t.Fatalf("want 3 busy refusals then 1 success, got %d starts:\n%s", starts(ok), ok.calls)
	}
	if !strings.Contains(ok.out, `"agent":"parent-kid"`) || strings.Contains(ok.out, "agent_pane_busy") {
		t.Fatalf("success output must be the final start reply only:\n%s", ok.out)
	}

	stuck := run("99", "")
	if stuck.err == nil {
		t.Fatalf("busy forever must fail:\n%s", stuck.out)
	}
	if starts(stuck) != 10 {
		t.Fatalf("busy forever must stop after 10 attempts, got %d", starts(stuck))
	}
	if !strings.Contains(stuck.out, "agent_pane_busy") || !strings.Contains(stuck.out, "rc=1") {
		t.Fatalf("busy forever must surface herdr's error and the shim's rc line:\n%s", stuck.out)
	}

	taken := run("0", `{"error":{"code":"agent_name_taken","message":"agent parent-kid already exists"}}`+"\n")
	if taken.err == nil || starts(taken) != 1 {
		t.Fatalf("other errors must not be retried: err=%v starts=%d\n%s", taken.err, starts(taken), taken.out)
	}
	if !strings.Contains(taken.out, "agent_name_taken") {
		t.Fatalf("other errors must reach stderr unchanged:\n%s", taken.out)
	}
}

func TestHerdrShimShowsDaemonSpawnBeginRefusalInsteadOfFailingSilently(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("herdr shim uses POSIX shell")
	}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/pane-authorize"):
			_, _ = w.Write([]byte(`{"allowed":true,"pane_id":"p1"}`))
		case strings.HasSuffix(r.URL.Path, "/relay/spawn/begin"):
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"too many spawns in flight for this bot; retry later","reason":"spawn_permit_cap"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer stub.Close()
	root := t.TempDir()
	calls := filepath.Join(root, "calls")
	fakeHerdr := filepath.Join(root, "herdr")
	if err := os.WriteFile(fakeHerdr, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+calls+"\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(root, "herdr.sh")
	if err := os.WriteFile(shim, []byte(HerdrShim()), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "/bin/sh", shim, "agent", "start", "parent-kid", "--kind", "codex", "--pane", "p1")
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + root,
		"TMPDIR=" + root,
		"AM_BOT_ID=fakebot",
		"AM_BOT_TOKEN=faketoken",
		"AM_AGENT_NAME=parent",
		"AM_KIND=codex",
		"AM_DAEMON_URL=" + stub.URL,
		"AM_REAL_HERDR=" + fakeHerdr,
		"HERDR_PANE_ID=p0",
	}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("refused begin must fail the start:\n%s", out)
	}
	if !strings.Contains(string(out), "too many spawns in flight for this bot; retry later") {
		t.Fatalf("daemon refusal text must reach the caller:\n%s", out)
	}
	data, _ := os.ReadFile(calls)
	if strings.Contains(string(data), "agent start") {
		t.Fatalf("herdr must not run after a refused begin, calls:\n%s", data)
	}
}
