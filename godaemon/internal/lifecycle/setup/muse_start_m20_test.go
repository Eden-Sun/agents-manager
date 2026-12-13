package setup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func museRunEnv() map[string]string {
	return map[string]string{"AM_RUN_ID": "run-1"}
}

func TestInjectedArgsLocalMuseOrderAndHooksFile(t *testing.T) {
	h := newHarness(t, "")
	ctx := t.Context()
	bot := testBot(muse.Kind)
	args, err := h.InjectedArgs(ctx, bot, localProject(), museRunEnv())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(h.Meta.DataDir(), "bots", "b", "run-1-"+muse.HooksFile)
	want := append(append(append(muse.LaunchArgs(), PermissionArgs(muse.Kind, true, false)...), museHUDArgs()...), muse.HookArgs(path)...)
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("muse args order = %q\nwant %q", args, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("hooks file mode = %v, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var events map[string][]struct {
		Hooks []struct {
			Command string `json:"command"`
			Async   *bool  `json:"async"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &events); err != nil {
		t.Fatalf("hooks file is not JSON: %v", err)
	}
	if _, bad := events["PreToolUse"]; bad {
		t.Fatal("muse hooks must not subscribe PreToolUse")
	}
	if _, bad := events["SubagentStop"]; bad {
		t.Fatal("muse hooks must not subscribe SubagentStop")
	}
	stop, ok := events["Stop"]
	if !ok || len(stop) == 0 || len(stop[0].Hooks) == 0 || !strings.Contains(stop[0].Hooks[0].Command, "hook muse --bot b") {
		t.Fatalf("Stop hook missing or wrong: %v raw=%s", events["Stop"], raw)
	}
	interrupt, ok := events["Interrupt"]
	if !ok || len(interrupt) == 0 || len(interrupt[0].Hooks) == 0 || interrupt[0].Hooks[0].Async == nil || !*interrupt[0].Hooks[0].Async {
		t.Fatalf("Interrupt hook must be async: %v", events["Interrupt"])
	}
	if _, ok := events["PostLLMCall"]; !ok {
		t.Fatalf("local muse hooks must include PostLLMCall: %v", raw)
	}
}

func TestInjectedArgsLocalMuseWithoutHookInjection(t *testing.T) {
	h := newHarness(t, "")
	bot := testBot(muse.Kind)
	bot.InjectHooks = 0
	args, err := h.InjectedArgs(t.Context(), bot, localProject(), museRunEnv())
	if err != nil {
		t.Fatal(err)
	}
	want := append(append(muse.LaunchArgs(), PermissionArgs(muse.Kind, true, false)...), museHUDArgs()...)
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("muse args without hooks = %q\nwant %q", args, want)
	}
	path := filepath.Join(h.Meta.DataDir(), "bots", "b", "run-1-"+muse.HooksFile)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hooks file stat err = %v, want not exist", err)
	}
}

func TestMuseHookCredentialStaysOutOfArgv(t *testing.T) {
	h := newHarness(t, "")
	bot := testBot(muse.Kind)
	bot.HookToken = "sekret-token-123"
	args, err := h.InjectedArgs(t.Context(), bot, localProject(), museRunEnv())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(args, " "), bot.HookToken) {
		t.Fatalf("hook credential leaked into argv: %q", args)
	}
	path := filepath.Join(h.Meta.DataDir(), "bots", "b", "run-1-"+muse.HooksFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), bot.HookToken) {
		t.Fatalf("hook credential leaked into the hooks file: %s", raw)
	}
	if !strings.Contains(string(raw), "--env-file") {
		t.Fatalf("hook command must source the env file instead of carrying the credential: %s", raw)
	}
}

func TestMuseHooksAreIsolatedByRun(t *testing.T) {
	h := newHarness(t, "")
	bot := testBot(muse.Kind)
	ctx := t.Context()
	botDir := filepath.Join(h.Meta.DataDir(), "bots", "b")
	for _, run := range []string{"run-old", "run-new"} {
		args, err := h.InjectedArgs(ctx, bot, localProject(), map[string]string{"AM_RUN_ID": run})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(botDir, run+"-muse-hooks.json")
		if got := args[len(args)-1]; got != "hooks=@"+path {
			t.Fatalf("run %s used %q", run, got)
		}
	}
	for _, run := range []string{"run-old", "run-new"} {
		raw, err := os.ReadFile(filepath.Join(botDir, run+"-muse-hooks.json"))
		if err != nil || !strings.Contains(string(raw), "muse-hook-env/"+run) {
			t.Fatalf("run %s lost its settings: %v", run, err)
		}
	}
}

func TestRemoteMuseHooksAreIsolatedByRun(t *testing.T) {
	h := newHarness(t, "")
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.hosts.homes["box"] = home
	h.exec.handler = shellRun()
	ctx := t.Context()
	bot := testBot(muse.Kind)
	host, ok := h.hosts.Lookup(ctx, "box")
	if !ok {
		t.Fatal("remote fixture unavailable")
	}
	for _, run := range []string{"run-old", "run-new"} {
		if _, err := h.installRemoteHook(ctx, host, bot, "", false, run); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := h.remoteBotDir(ctx, host, bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"run-old", "run-new"} {
		p := filepath.Join(dir.Dir, run+"-muse-hooks.json")
		raw, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(raw), "muse-hook-env/"+run) {
			t.Fatalf("run %s lost its remote settings: %v", run, err)
		}
	}
}

func TestInjectedArgsRemoteMuseRefusesWhenTheShimSyncFails(t *testing.T) {
	h := newHarness(t, "")
	h.exec.handler = func(_ string, _ string, stdin []byte) (ports.ExecResult, error) {
		if strings.Contains(string(stdin), "AM_SHIM_EOF_muse") {
			return ports.ExecResult{ExitCode: 1, Stderr: "disk full"}, nil
		}
		return ports.ExecResult{Stdout: "AM_INSTALLED\n"}, nil
	}
	_, err := h.InjectedArgs(context.Background(), testBot(muse.Kind), boxProject(), museRunEnv())
	if err == nil {
		t.Fatal("remote muse with a failed shim sync must refuse to start")
	}
}

func museIdentityHarness(t *testing.T, shadowFail bool) *harness {
	t.Helper()
	h := newHarness(t, "")
	h.Identities = func(context.Context, string) []tools.Identity {
		return []tools.Identity{{Name: "mu1", Kind: muse.Kind, Env: map[string]string{
			"CLAUDE_CONFIG_DIR": "/claude-home",
			"CODEX_HOME":        "/codex-home",
			"XDG_DATA_HOME":     "/xdg-data",
			"XDG_CONFIG_HOME":   "/xdg-config",
		}}}
	}
	if shadowFail {
		h.exec.handler = func(_ string, cmd string, stdin []byte) (ports.ExecResult, error) {
			if strings.Contains(cmd, "am_xdg_shadow") || strings.Contains(string(stdin), "am_xdg_shadow") {
				return ports.ExecResult{ExitCode: 1, Stderr: "mkdir failed"}, nil
			}
			return ports.ExecResult{}, nil
		}
	} else {
		h.exec.handler = replies(func(string) (string, error) { return "", nil })
	}
	return h
}

func TestPaneEnvMuseDropsForeignKindDirs(t *testing.T) {
	h := museIdentityHarness(t, false)
	env := paneEnv(t, h, muse.Kind, "local", func(b *harnessBot) { b.Identity = ptr("mu1") })
	absent(t, env, "CLAUDE_CONFIG_DIR", "CODEX_HOME")
	if env[muse.NoAutoUpdateVar] != "1" {
		t.Fatalf("%s = %q, want 1", muse.NoAutoUpdateVar, env[muse.NoAutoUpdateVar])
	}
}

func TestPaneEnvMuseSurvivesAShadowFailure(t *testing.T) {
	h := museIdentityHarness(t, true)
	env := paneEnv(t, h, muse.Kind, "local", func(b *harnessBot) { b.Identity = ptr("mu1") })
	if env == nil {
		t.Fatal("pane env must still be produced when the shadow setup fails")
	}
}

func TestRemoteMuseAcceptsLinkedTrustedRoots(t *testing.T) {
	for _, layer := range []string{"home", "data"} {
		t.Run(layer, func(t *testing.T) {
			h := newHarness(t, "")
			h.exec.handler = shellRun()
			home := t.TempDir()
			link := filepath.Join(home, h.remoteRoot())
			if layer == "home" {
				link = filepath.Join(home, "linked home")
				home = link
			}
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), link); err != nil {
				t.Fatal(err)
			}
			h.hosts.homes["box"] = home
			args := inject(t, h, muse.Kind, true, museRunEnv())
			dir := filepath.Join(home, h.remoteRoot(), "bots", "b")
			path := filepath.Join(dir, "run-1-"+muse.HooksFile)
			if args[len(args)-1] != "hooks=@"+path {
				t.Fatalf("hook argument = %q", args[len(args)-1])
			}
			if raw, err := os.ReadFile(path); err != nil || !strings.Contains(string(raw), muse.RunEnvDir+"/run-1") {
				t.Fatalf("hook settings missing the run environment: %v", err)
			}
		})
	}
}

func TestRemoteMuseRejectsLinkedBotDirectories(t *testing.T) {
	for _, layer := range []string{"bots", "bot"} {
		t.Run(layer, func(t *testing.T) {
			h := newHarness(t, "")
			h.exec.handler = shellRun()
			home, outside := t.TempDir(), t.TempDir()
			h.hosts.homes["box"] = home
			link := filepath.Join(home, h.remoteRoot(), "bots")
			if layer == "bot" {
				link = filepath.Join(link, "b")
			}
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, link); err != nil {
				t.Fatal(err)
			}
			if _, err := h.InjectedArgs(t.Context(), testBot(muse.Kind), boxProject(), museRunEnv()); err == nil {
				t.Fatal("installation accepted a linked bot directory")
			}
			if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
				t.Fatalf("link target changed: %v, %v", entries, err)
			}
		})
	}
}
