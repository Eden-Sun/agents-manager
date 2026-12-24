package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func paneEnv(t *testing.T, h *harness, kind, host string, mutate func(*harnessBot)) map[string]string {
	t.Helper()
	hb := &harnessBot{Bot: testBot(kind)}
	if mutate != nil {
		mutate(hb)
	}
	env, err := h.PaneEnv(t.Context(), hb.Bot, host, "run-1", "proj-alfa", hb.shim)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func absent(t *testing.T, env map[string]string, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if v, ok := env[k]; ok {
			t.Errorf("%s = %q must be absent", k, v)
		}
	}
}

func TestReservedInstanceKeysIgnoreCustomEnv(t *testing.T) {
	for _, instance := range []string{"", "a1b2"} {
		for _, local := range []*string{ptr("/data/iso"), nil} {
			for _, custom := range []*string{ptr("forged"), ptr(""), nil} {
				env := map[string]string{}
				if custom != nil {
					env["AM_INSTANCE"], env["AM_DATA_DIR"] = *custom, *custom
				}
				reserveInstanceEnv(env, instance, local)
				if v, ok := env["AM_INSTANCE"]; ok != (instance != "") || v != instance {
					t.Error("instance", v)
				}
				if v, ok := env["AM_DATA_DIR"]; ok != (local != nil) || (ok && v != *local) {
					t.Error("data dir", v)
				}
			}
		}
	}
}

func TestARemoteHostWithExpertRefusesAPaneWithoutDaemonURL(t *testing.T) {
	h := newHarness(t, "")
	_, err := h.PaneEnv(t.Context(), testBot("claude"), "strict", "run", "name", nil)
	if err == nil || !strings.Contains(err.Error(), "daemon_url") {
		t.Fatal(err)
	}
}

func TestDaemonURLIsOwnedByTheDaemonAndNeverGuessed(t *testing.T) {
	h := newHarness(t, "")
	forged := func(b *harnessBot) { b.EnvJSON = `{"AM_DAEMON_URL":"http://forged"}` }
	equal(t, paneEnv(t, h, "claude", localHost, forged)["AM_DAEMON_URL"], "http://127.0.0.1:7791")
	absent(t, paneEnv(t, h, "claude", "box", forged), "AM_DAEMON_URL")
	h.hosts.urls["box"] = "http://100.64.0.1:7791"
	equal(t, paneEnv(t, h, "claude", "box", forged)["AM_DAEMON_URL"], "http://100.64.0.1:7791")
}

func TestAPaneGetsItsOwnOutboxThatCustomEnvCannotMove(t *testing.T) {
	h := newHarness(t, "")
	want := filepath.Join(h.Meta.DataDir(), "outbox", "b")
	equal(t, paneEnv(t, h, "claude", localHost, nil)["AM_OUTBOX"], want)
	if st, err := os.Stat(want); err != nil || !st.IsDir() {
		t.Fatal("outbox must exist", err)
	}
	custom := func(b *harnessBot) { b.EnvJSON = `{"AM_OUTBOX":"/elsewhere","FOO":"kept"}` }
	env := paneEnv(t, h, "claude", localHost, custom)
	equal(t, env["AM_OUTBOX"], want)
	equal(t, env["FOO"], "kept")
	equal(t, paneEnv(t, h, "claude", "box", custom)["AM_OUTBOX"], "/home/remote/.config/agents-manager/outbox/b")
	for _, home := range []string{"relative", "/a/../b", "/a\nb"} {
		if _, ok := remoteOutboxDir(home, "", "b"); ok {
			t.Error(home)
		}
	}
}

func TestPaneEnvDefaultsSharedGoCachesWithoutOverridingCustom(t *testing.T) {
	h := newHarness(t, "")
	env := paneEnv(t, h, "claude", "box", nil)
	equal(t, env["GOCACHE"], "/home/remote/.cache/go-build")
	equal(t, env["GOMODCACHE"], "/home/remote/go/pkg/mod")
	custom := func(b *harnessBot) { b.EnvJSON = `{"GOCACHE":"/custom/gocache","GOMODCACHE":"/custom/gomod"}` }
	overridden := paneEnv(t, h, "claude", "box", custom)
	equal(t, overridden["GOCACHE"], "/custom/gocache")
	equal(t, overridden["GOMODCACHE"], "/custom/gomod")
}

func TestBotAPITokenIsReservedAndIndependentOfHooks(t *testing.T) {
	h := newHarness(t, "")
	for _, enabled := range []int64{0, 1} {
		env := paneEnv(t, h, "claude", localHost, func(b *harnessBot) {
			b.InjectHooks = enabled
			b.EnvJSON = `{"AM_BOT_ID":"forged","AM_BOT_TOKEN":"forged","AM_HOOK_TOKEN":"forged"}`
		})
		equal(t, env["AM_BOT_ID"], "b")
		equal(t, env["AM_BOT_TOKEN"], "t")
		if v, ok := env["AM_HOOK_TOKEN"]; ok != (enabled == 1) || (ok && v != "t") {
			t.Error("hook token", v, ok)
		}
	}
}

func TestPaneEnvBaseKeys(t *testing.T) {
	h := newHarness(t, "")
	env := paneEnv(t, h, "claude", localHost, func(b *harnessBot) { b.Model, b.Effort = ptr("m"), ptr(" ") })
	for k, v := range map[string]string{"AM_AGENT_NAME": "proj-alfa", "AM_KIND": "claude", "AM_PROJECT_ID": "p", "AM_WORKSPACE_ID": "ws-1", "AM_MODEL": "m", "AM_RUN_ID": "run-1", "AM_PORT": "7791", "AM_CONFIG_PATH": "/cfg/config.toml", "AM_PROJECT_MODE": "parent_child", "CLAUDECODE": "", "CLAUDE_CODE_CHILD_SESSION": "", "CLAUDE_CODE_RETRY_WATCHDOG": "1", "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG": "1"} {
		if got, ok := env[k]; !ok || got != v {
			t.Errorf("%s = %q, %v", k, got, ok)
		}
	}
	absent(t, env, "AM_EFFORT", "CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION", "AM_INSTANCE")
	if isWindows {
		equal(t, env["PATH"], os.Getenv("PATH"))
	} else {
		absent(t, env, "PATH")
	}
	equal(t, paneEnv(t, h, "agy", localHost, nil)["AGY_CLI_DISABLE_AUTO_UPDATE"], "true")
	absent(t, paneEnv(t, h, "codex", localHost, nil), "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG")
	forced := paneEnv(t, h, "claude", localHost, func(b *harnessBot) { b.EnvJSON = `{"CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG":"0"}` })
	equal(t, forced["CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG"], "1")
	off := paneEnv(t, h, "claude", "box", func(b *harnessBot) { b.EnvJSON = `{"CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION":"false"}` })
	equal(t, off["CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION"], "false")
	absent(t, off, "AM_PORT", "AM_DAEMON_EXE", "AM_CONFIG_PATH", "AM_DATA_DIR")
}

func TestAPaneListsTheIdentitiesItsHostCanUse(t *testing.T) {
	h := newHarness(t, "")
	h.Identities = func(context.Context, string) []tools.Identity {
		return []tools.Identity{
			{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/.claude-cc1"}},
			{Name: "cx1", Kind: "codex", Env: map[string]string{"CODEX_HOME": "~/.codex-cx1", "OPENAI_API_KEY": "sk-secret"}},
			{Name: "bad;", Kind: "claude"},
			{Name: "ag0", Kind: "agy"},
		}
	}
	equal(t, paneEnv(t, h, "claude", "box", nil)["AM_IDENTITIES"], "claude/cc1:CLAUDE_CONFIG_DIR=/home/remote/.claude-cc1;codex/cx1:CODEX_HOME=/home/remote/.codex-cx1;agy/ag0:HOME=/home/remote")
	env := paneEnv(t, h, "claude", "box", func(b *harnessBot) { b.Identity = ptr("cc1") })
	equal(t, env["CLAUDE_CONFIG_DIR"], "/home/remote/.claude-cc1")
}

func TestPaneEnvPATH(t *testing.T) {
	h := newHarness(t, "")
	h.hosts.paths["box"] = "/opt/tools/bin:$HOME/.local/bin"
	h.hosts.homes["box"] = "/home/u"
	shim := "/home/u/.config/agents-manager/bots/B/bin"
	remote := paneEnv(t, h, "claude", "box", func(b *harnessBot) { b.shim = &shim })
	equal(t, remote["PATH"], shim+":/opt/tools/bin:/home/u/.local/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin")
	h.DaemonPATH = ptr("/x/bots/other/bin:/usr/bin::" + shim + "/:/bin")
	local := paneEnv(t, h, "claude", localHost, func(b *harnessBot) { b.shim = &shim })
	if isWindows {
		equal(t, local["PATH"], os.Getenv("PATH"))
	} else {
		equal(t, local["PATH"], shim+":/usr/bin:/bin")
	}
}

func TestPaneEnvFailsClosed(t *testing.T) {
	h := newHarness(t, "")
	h.hosts.homeErr = errors.New("injected remote HOME read failure")
	_, err := h.PaneEnv(t.Context(), testBot("claude"), "box", "run", "n", nil)
	if err == nil || !strings.Contains(err.Error(), "HOME") || len(h.exec.calls) != 0 {
		t.Fatal(err)
	}
	h.hosts.homeErr = nil
	h.hosts.stale = true
	if _, err := h.PaneEnv(t.Context(), testBot("claude"), "box", "run", "n", nil); err == nil {
		t.Fatal("stale fence")
	}
	if _, err := h.PaneEnv(t.Context(), testBot("claude"), "nowhere", "run", "n", nil); err == nil {
		t.Fatal("unknown host")
	}
}

func TestPaneEnvReservedKeysCannotBeForgedByBotOrIdentityEnv(t *testing.T) {
	h := newHarness(t, "")
	forged := func(b *harnessBot) {
		b.EnvJSON = `{"AM_RUN_ID":"forged-run","AM_AGENT_NAME":"forged","AM_KIND":"forged","AM_PROJECT_ID":"forged","AM_WORKSPACE_ID":"forged","AM_MODEL":"forged","AM_PORT":"1","AM_DAEMON_EXE":"/forged","AM_CONFIG_PATH":"/forged","AM_IDENTITIES":"forged","PATH":"/forged","AM_CHILD_OF":"someone","AM_CHILD_SPAWN_ID":"forged-spawn","AM_CHILD_TOKEN":"forged-token","AM_INSTRUCTIONS_FILE":"/forged-instructions","AM_KEEP_CLI_DOCS":"1","AM_PERSONA_FILE":"/forged-persona","CLAUDECODE":"1","CLAUDE_CODE_CHILD_SESSION":"child","CLAUDE_CODE_RETRY_WATCHDOG":"0","AM_CUSTOM_UNRELATED":"kept-am","FOO":"kept"}`
	}
	env := paneEnv(t, h, "claude", localHost, forged)
	for k, want := range map[string]string{"AM_RUN_ID": "run-1", "AM_AGENT_NAME": "proj-alfa", "AM_KIND": "claude", "AM_PROJECT_ID": "p", "AM_WORKSPACE_ID": "ws-1", "AM_PORT": "7791", "AM_CONFIG_PATH": "/cfg/config.toml", "CLAUDECODE": "", "CLAUDE_CODE_CHILD_SESSION": "", "AM_CHILD_OF": "", "AM_CHILD_SPAWN_ID": "", "AM_CHILD_TOKEN": "", "PATH": "/forged", "CLAUDE_CODE_RETRY_WATCHDOG": "0", "AM_CUSTOM_UNRELATED": "kept-am", "FOO": "kept"} {
		if env[k] != want {
			t.Errorf("%s = %q; want %q", k, env[k], want)
		}
	}
	for _, k := range []string{"AM_CHILD_OF", "AM_CHILD_SPAWN_ID", "AM_CHILD_TOKEN"} {
		if _, ok := env[k]; !ok {
			t.Errorf("%s must be present and empty", k)
		}
	}
	if env["AM_IDENTITIES"] == "forged" {
		t.Errorf("daemon-owned key forged by bot env: AM_IDENTITIES=%q", env["AM_IDENTITIES"])
	}
	h.Identities = func(context.Context, string) []tools.Identity {
		return []tools.Identity{{Name: "cc9", Kind: "claude", Env: map[string]string{"AM_RUN_ID": "forged-id", "AM_CHILD_OF": "someone", "AM_CHILD_TOKEN": "forged-id-token", "PATH": "/forged-id", "ID_ONLY": "kept"}}}
	}
	env = paneEnv(t, h, "claude", localHost, func(b *harnessBot) { b.Identity = ptr("cc9") })
	equal(t, env["AM_RUN_ID"], "run-1")
	equal(t, env["AM_CHILD_OF"], "")
	equal(t, env["AM_CHILD_TOKEN"], "")
	equal(t, env["PATH"], "/forged-id")
	equal(t, env["ID_ONLY"], "kept")
	absent(t, paneEnv(t, h, "claude", localHost, forged), "AM_INSTRUCTIONS_FILE", "AM_KEEP_CLI_DOCS", "AM_PERSONA_FILE")
}

func TestPaneEnvChildBotKeepsChildIdentityUntouchedByDaemon(t *testing.T) {
	h := newHarness(t, "")
	env := paneEnv(t, h, "claude", localHost, func(b *harnessBot) {
		b.ManagedBy = "child"
		b.EnvJSON = `{"AM_CHILD_OF":"someone","AM_CHILD_TOKEN":"forged"}`
	})
	absent(t, env, "AM_CHILD_OF", "AM_CHILD_SPAWN_ID", "AM_CHILD_TOKEN")
}

func TestIsolatedInstanceEnvWinsOverIdentityAndBotEnv(t *testing.T) {
	h := newHarness(t, "")
	h.Identities = func(context.Context, string) []tools.Identity {
		return []tools.Identity{{Name: "cc9", Kind: "claude", Env: map[string]string{"AM_INSTANCE": "forged", "AM_DATA_DIR": "/identity/dir", "ID_ONLY": "kept"}}}
	}
	layers := []func(*harnessBot){
		func(b *harnessBot) { b.Identity = ptr("cc9") },
		func(b *harnessBot) {
			b.EnvJSON = `{"AM_INSTANCE":"forged-by-bot","AM_DATA_DIR":"/bot/dir","FOO":"kept"}`
		},
	}
	for _, layer := range layers {
		for _, instance := range []string{"", "a1b2"} {
			h.Instance = instance
			for _, host := range []string{localHost, "box"} {
				env := paneEnv(t, h, "claude", host, layer)
				if env["AM_INSTANCE"] != instance {
					t.Error("instance", env["AM_INSTANCE"])
				}
				if host == localHost {
					equal(t, env["AM_DATA_DIR"], h.Meta.DataDir())
				} else {
					absent(t, env, "AM_DATA_DIR")
				}
			}
		}
	}
}
