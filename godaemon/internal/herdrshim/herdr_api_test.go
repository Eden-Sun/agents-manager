package herdrshim

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHerdrShimMuseChildContributorModeFollowsAPIMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("herdr shim uses POSIX shell")
	}
	root := t.TempDir()
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/api/pane-authorize") {
			_, _ = w.Write([]byte(`{"allowed":true,"pane_id":"p1"}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/relay/spawn/begin") {
			_, _ = w.Write([]byte(`{"permit_id":"permit-1","spawn_id":"spawn-1","child_token":"child-1"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer stub.Close()
	fakeHerdr := filepath.Join(root, "herdr")
	calls := filepath.Join(root, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + calls + "\"\ncase \"$*\" in *\"agent get\"*) printf '{\"pane_id\":\"p1\"}\\n';; *\"pane get\"*) printf '{}\\n';; esac\nexit 0\n"
	if err := os.WriteFile(fakeHerdr, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(root, "herdr.sh")
	if err := os.WriteFile(shim, []byte(HerdrShim()), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(parentModel string, extra ...string) string {
		t.Helper()
		if err := os.Remove(calls); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		args := append([]string{"agent", "start", "parent-kid", "--kind", "muse", "--pane", "p1"}, extra...)
		cmd := exec.CommandContext(t.Context(), "/bin/sh", append([]string{shim}, args...)...)
		cmd.Env = []string{
			"PATH=/usr/bin:/bin",
			"HOME=" + root,
			"AM_BOT_ID=fakebot",
			"AM_BOT_TOKEN=faketoken",
			"AM_AGENT_NAME=parent",
			"AM_KIND=muse",
			"AM_MODEL=" + parentModel,
			"AM_DAEMON_URL=" + stub.URL,
			"AM_REAL_HERDR=" + fakeHerdr,
			"HERDR_PANE_ID=p0",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("shim failed: %v\n%s", err, out)
		}
		data, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	apiCalls := run("muse-ember-1.1-api")
	if strings.Contains(apiCalls, "--contributor-mode") {
		t.Fatalf("api child must not get contributor mode:\n%s", apiCalls)
	}
	if !strings.Contains(apiCalls, "muse-ember-1.1-api") || !strings.Contains(apiCalls, "--disable-sandbox") {
		t.Fatalf("api child args must keep the alias and sandbox flag:\n%s", apiCalls)
	}
	explicit := run("muse-ember-1.1", "--", "--model", "muse-ember-1.1-api")
	if strings.Contains(explicit, "--contributor-mode") {
		t.Fatalf("explicit api model child must not get contributor mode:\n%s", explicit)
	}
	planCalls := run("muse-ember-1.1")
	if !strings.Contains(planCalls, "--contributor-mode on") {
		t.Fatalf("plan child must keep contributor mode:\n%s", planCalls)
	}
}

func TestHerdrShimMuseClaudeKindTranslatesForRealHerdrAndRespectsExplicitEffort(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("herdr shim uses POSIX shell")
	}
	var beginKind atomic.Value
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/api/pane-authorize") {
			_, _ = w.Write([]byte(`{"allowed":true,"pane_id":"p1"}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/relay/spawn/begin") {
			if err := r.ParseForm(); err == nil {
				beginKind.Store(r.PostForm.Get("kind"))
			}
			_, _ = w.Write([]byte(`{"permit_id":"permit-1","spawn_id":"spawn-1","child_token":"child-1"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer stub.Close()
	root := t.TempDir()
	fakeHerdr := filepath.Join(root, "herdr")
	calls := filepath.Join(root, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + calls + "\"\ncase \"$*\" in *\"agent get\"*) printf '{\"pane_id\":\"p1\"}\\n';; *\"pane get\"*) printf '{}\\n';; esac\nexit 0\n"
	if err := os.WriteFile(fakeHerdr, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(root, "herdr.sh")
	if err := os.WriteFile(shim, []byte(HerdrShim()), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(extra ...string) string {
		t.Helper()
		if err := os.Remove(calls); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		args := append([]string{"agent", "start", "parent-kid", "--pane", "p1"}, extra...)
		cmd := exec.CommandContext(t.Context(), "/bin/sh", append([]string{shim}, args...)...)
		cmd.Env = []string{
			"PATH=/usr/bin:/bin",
			"HOME=" + root,
			"AM_BOT_ID=fakebot",
			"AM_BOT_TOKEN=faketoken",
			"AM_AGENT_NAME=parent",
			"AM_CHILD_OF=",
			"AM_KIND=muse-claude",
			"AM_MODEL=muse-ember-1.1-api",
			"AM_EFFORT=high",
			"AM_DAEMON_URL=" + stub.URL,
			"AM_REAL_HERDR=" + fakeHerdr,
			"HERDR_PANE_ID=p0",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("shim failed: %v\n%s", err, out)
		}
		data, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	inherited := run("--kind", "muse-claude")
	if got, _ := beginKind.Load().(string); got != "muse-claude" {
		t.Fatalf("daemon spawn-begin must keep kind muse-claude, got %q", got)
	}
	if !strings.Contains(inherited, "--kind claude") || strings.Contains(inherited, "muse-claude") {
		t.Fatalf("real herdr must be called with --kind claude:\n%s", inherited)
	}
	if !strings.Contains(inherited, "--effort high") {
		t.Fatalf("child without --effort must inherit parent effort:\n%s", inherited)
	}
	explicit := run("--kind", "muse-claude", "--", "--effort", "low")
	if strings.Count(explicit, "--effort") != 1 || !strings.Contains(explicit, "--effort low") {
		t.Fatalf("explicit --effort must win with no inherited duplicate:\n%s", explicit)
	}
	eqForm := run("--kind=muse-claude")
	if !strings.Contains(eqForm, "--kind=claude") || strings.Contains(eqForm, "muse-claude") {
		t.Fatalf("--kind=muse-claude must reach real herdr as --kind=claude:\n%s", eqForm)
	}
}
