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
	for _, c := range []struct {
		args            []string
		trust, approval int
	}{
		{nil, 1, 1},
		{[]string{"--", "--approval-mode", "on-request"}, 1, 0},
		{[]string{"--", "--approval-mode=untrusted"}, 1, 0},
		{[]string{"--", "--permission-profile", "x"}, 1, 0},
		{[]string{"--", "--trust-workspace"}, 1, 1},
		{[]string{"--", "--yolo"}, 0, 0},
	} {
		got := run("muse-ember-1.1", c.args...)
		if strings.Count(got, "--trust-workspace") != c.trust || strings.Count(got, "--approval-mode never") != c.approval {
			t.Errorf("%q: a bot's child must not stop at questions unless its caller chose so:\n%s", c.args, got)
		}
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

func TestHerdrShimMuseClaudeChildFromPlainClaudeParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("herdr shim uses POSIX shell")
	}
	var beginKind, beginModel atomic.Value
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/api/pane-authorize") {
			_, _ = w.Write([]byte(`{"allowed":true,"pane_id":"p1"}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/relay/spawn/begin") {
			if err := r.ParseForm(); err == nil {
				beginKind.Store(r.PostForm.Get("kind"))
				beginModel.Store(r.PostForm.Get("model"))
			}
			_, _ = w.Write([]byte(`{"permit_id":"permit-1","spawn_id":"spawn-1","child_token":"child-1"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer stub.Close()
	root := t.TempDir()
	metaDir := filepath.Join(root, ".claude-meta-api")
	if err := os.MkdirAll(metaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	customDir := filepath.Join(root, "custom-config")
	tmpDir := filepath.Join(root, "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatal(err)
	}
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
	type shimResult struct {
		calls, env, out string
		err             error
	}
	run := func(extra ...string) shimResult {
		t.Helper()
		if err := os.Remove(calls); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		for _, p := range func() []string { fs, _ := filepath.Glob(filepath.Join(tmpDir, "am-env.*")); return fs }() {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
		args := append([]string{"agent", "start", "parent-kid", "--pane", "p1"}, extra...)
		cmd := exec.CommandContext(t.Context(), "/bin/sh", append([]string{shim}, args...)...)
		cmd.Env = []string{
			"PATH=/usr/bin:/bin",
			"HOME=" + root,
			"TMPDIR=" + tmpDir,
			"AM_BOT_ID=fakebot",
			"AM_BOT_TOKEN=faketoken",
			"AM_AGENT_NAME=parent",
			"AM_CHILD_OF=",
			"AM_KIND=claude",
			"AM_MODEL=claude-opus-4-8",
			"AM_EFFORT=low",
			"CLAUDE_CONFIG_DIR=" + filepath.Join(root, ".claude-parent"),
			"ANTHROPIC_API_KEY=parent-secret",
			"ANTHROPIC_BASE_URL=https://api.anthropic.com",
			"ANTHROPIC_FOO_BAR=1",
			"CLAUDE_CODE_OAUTH_TOKEN=parent-token",
			"AM_IDENTITIES=muse-claude/ccx:CLAUDE_CONFIG_DIR=" + customDir,
			"AM_DAEMON_URL=" + stub.URL,
			"AM_REAL_HERDR=" + fakeHerdr,
			"HERDR_PANE_ID=p0",
		}
		out, err := cmd.CombinedOutput()
		callsData, _ := os.ReadFile(calls)
		envData := ""
		for _, p := range func() []string { fs, _ := filepath.Glob(filepath.Join(tmpDir, "am-env.*")); return fs }() {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			envData += string(b)
		}
		return shimResult{calls: string(callsData), env: envData, out: string(out), err: err}
	}
	metaEnv := "export CLAUDE_CONFIG_DIR='" + metaDir + "'"
	checkDefault := func(r shimResult, label string) {
		t.Helper()
		if r.err != nil {
			t.Fatalf("%s: shim failed: %v\n%s", label, r.err, r.out)
		}
		if got, _ := beginKind.Load().(string); got != "muse-claude" {
			t.Fatalf("%s: daemon spawn-begin kind = %q, want muse-claude", label, got)
		}
		if got, _ := beginModel.Load().(string); got != "muse-ember-1.1-api" {
			t.Fatalf("%s: daemon spawn-begin model = %q, want muse-ember-1.1-api", label, got)
		}
		if strings.Contains(r.calls, "muse-claude") || strings.Contains(r.calls, "cmuse") {
			t.Fatalf("%s: real herdr must not see muse-claude/cmuse:\n%s", label, r.calls)
		}
		if !strings.Contains(r.calls, "--model muse-ember-1.1-api") {
			t.Fatalf("%s: child must get default --model muse-ember-1.1-api:\n%s", label, r.calls)
		}
		if strings.Count(r.calls, "--effort") != 1 || !strings.Contains(r.calls, "--effort high") {
			t.Fatalf("%s: child must get exactly the default --effort high (parent effort is low):\n%s", label, r.calls)
		}
		if !strings.Contains(r.env, metaEnv) || strings.Contains(r.env, ".claude-parent") {
			t.Fatalf("%s: child env must export %q and not the parent config dir:\n%s", label, metaEnv, r.env)
		}
		for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "ANTHROPIC_FOO_BAR", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_SUBAGENT_MODEL", "ENABLE_TOOL_SEARCH"} {
			if !strings.Contains(r.env, "unset ") || !strings.Contains(r.env, key) {
				t.Fatalf("%s: child env must unset parent Anthropic key %s:\n%s", label, key, r.env)
			}
		}
	}
	plain := run("--kind", "muse-claude")
	checkDefault(plain, "muse-claude")
	if !strings.Contains(plain.calls, "--kind claude") {
		t.Fatalf("muse-claude must reach real herdr as --kind claude:\n%s", plain.calls)
	}
	alias := run("--kind", "cmuse")
	checkDefault(alias, "cmuse")
	if !strings.Contains(alias.calls, "--kind claude") {
		t.Fatalf("cmuse must reach real herdr as --kind claude:\n%s", alias.calls)
	}
	eqAlias := run("--kind=cmuse")
	checkDefault(eqAlias, "cmuse eq form")
	if !strings.Contains(eqAlias.calls, "--kind=claude") {
		t.Fatalf("--kind=cmuse must reach real herdr as --kind=claude:\n%s", eqAlias.calls)
	}
	explicit := run("--kind", "cmuse", "--", "--model", "muse-ember-1.1", "--effort", "low")
	if explicit.err != nil {
		t.Fatalf("explicit muse model: shim failed: %v\n%s", explicit.err, explicit.out)
	}
	if got, _ := beginModel.Load().(string); got != "muse-ember-1.1" {
		t.Fatalf("explicit model must reach daemon spawn-begin, got %q", got)
	}
	if !strings.Contains(explicit.calls, "--model muse-ember-1.1") || strings.Contains(explicit.calls, "muse-ember-1.1-api") {
		t.Fatalf("explicit model must win over the default:\n%s", explicit.calls)
	}
	if strings.Count(explicit.calls, "--effort") != 1 || !strings.Contains(explicit.calls, "--effort low") {
		t.Fatalf("explicit --effort must win with no default duplicate:\n%s", explicit.calls)
	}
	if !strings.Contains(explicit.env, metaEnv) {
		t.Fatalf("explicit muse child must still export the meta config dir:\n%s", explicit.env)
	}
	forbidden := run("--kind", "muse-claude", "--", "--model", "muse-other-1")
	if forbidden.err == nil || !strings.Contains(forbidden.out, "只允許") || strings.Contains(forbidden.calls, "agent start") {
		t.Fatalf("other muse model must be refused before agent start: err=%v\n%s\ncalls:\n%s", forbidden.err, forbidden.out, forbidden.calls)
	}
	if err := os.RemoveAll(metaDir); err != nil {
		t.Fatal(err)
	}
	missing := run("--kind", "cmuse")
	if missing.err == nil || !strings.Contains(missing.out, "設定目錄") || strings.Contains(missing.calls, "agent start") {
		t.Fatalf("missing meta config dir must refuse before agent start: err=%v\n%s\ncalls:\n%s", missing.err, missing.out, missing.calls)
	}
	identity := run("--kind", "muse-claude", "--identity", "ccx")
	if identity.err != nil {
		t.Fatalf("identity child: shim failed: %v\n%s", identity.err, identity.out)
	}
	customEnv := "export CLAUDE_CONFIG_DIR='" + customDir + "'"
	if !strings.Contains(identity.env, customEnv) || strings.Contains(identity.env, ".claude-meta-api") {
		t.Fatalf("identity child must keep its identity config dir:\n%s", identity.env)
	}
	if strings.Contains(identity.calls, "muse-ember-1.1-api") {
		t.Fatalf("identity child must not get the default meta model:\n%s", identity.calls)
	}
	if strings.Contains(identity.env, "ANTHROPIC_API_KEY") {
		t.Fatalf("identity child env must be unchanged (no Anthropic strip):\n%s", identity.env)
	}
}

func TestHerdrShimModelsUsageListsMuseClaudeAlias(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("herdr shim uses POSIX shell")
	}
	root := t.TempDir()
	fakeHerdr := filepath.Join(root, "herdr")
	if err := os.WriteFile(fakeHerdr, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(root, "herdr.sh")
	if err := os.WriteFile(shim, []byte(HerdrShim()), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "/bin/sh", shim, "models")
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + root,
		"AM_BOT_ID=fakebot",
		"AM_BOT_TOKEN=faketoken",
		"AM_REAL_HERDR=" + fakeHerdr,
		"HERDR_PANE_ID=p0",
	}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("models without --kind must fail, got success:\n%s", out)
	}
	if !strings.Contains(string(out), "muse-claude") || !strings.Contains(string(out), "cmuse") {
		t.Fatalf("models usage must list muse-claude and its cmuse alias:\n%s", out)
	}
}

func TestHerdrShimMuseClaudeKindKeepsArgumentOrderForRealHerdr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("herdr shim uses POSIX shell")
	}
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
	for _, c := range []struct {
		name  string
		extra []string
		want  string
	}{
		{"two-argument form", []string{"--kind", "muse-claude"}, "agent start parent-kid --pane p1 --kind claude -- --model muse-ember-1.1-api --effort high\n"},
		{"two-argument form with trailing model", []string{"--kind", "muse-claude", "--", "--model", "x"}, "agent start parent-kid --pane p1 --kind claude -- --model x\n"},
	} {
		got := run(c.extra...)
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: real herdr must get the arguments in the caller's order:\nwant line %q\ngot:\n%s", c.name, c.want, got)
		}
	}
}
