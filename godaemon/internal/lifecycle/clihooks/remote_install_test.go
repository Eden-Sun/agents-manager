package clihooks

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type installShell struct {
	*portstest.FakeHostExecPort
	home   string
	writes int
	before func(string) error
}

func (s *installShell) Exec(ctx context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	if !strings.Contains(script, "AM_SUM=") {
		s.writes++
	}
	if s.before != nil {
		if err := s.before(script); err != nil {
			return ports.ExecResult{}, err
		}
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-s")
	cmd.Dir = s.home
	cmd.Env = []string{"HOME=" + s.home, "PATH=/usr/bin:/bin"}
	cmd.Stdin = strings.NewReader("date() { echo 123; }\n" + script)
	out, err := cmd.Output()
	return ports.ExecResult{Stdout: string(out)}, err
}

func newInstallShell(t *testing.T) (*installShell, Remote) {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("requires a POSIX shell")
	}
	s := &installShell{FakeHostExecPort: portstest.NewFakeHostExecPort(nil), home: t.TempDir()}
	return s, Remote{Exec: s, Home: func(context.Context) (string, error) { return s.home, nil }}
}

func writeFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func fixtureContents(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func growJSON(text string) string {
	return `{"padding":"` + strings.Repeat("x", remoteReadLimit-len(text)-80) + `",` + text[1:]
}

func writeRemoteGuard(t *testing.T, home string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(home, ".config", "agents-manager", "kill-guard.sh")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRemoteAgyRefusesToInstallWhenTheGuardScriptIsMissingOrNotExecutable(t *testing.T) {
	s, r := newInstallShell(t)
	hooks := s.home + "/.gemini/config/hooks.json"
	a := RemoteAgy{Remote: r}
	if changed, err := a.Install(t.Context(), nil); changed || err == nil || !strings.Contains(err.Error(), "kill-guard.sh") || !strings.Contains(err.Error(), "missing or not executable") {
		t.Fatalf("missing guard: changed=%v err=%v", changed, err)
	}
	guard := writeRemoteGuard(t, s.home, 0600)
	if changed, err := a.Install(t.Context(), nil); changed || err == nil || !strings.Contains(err.Error(), "kill-guard.sh") {
		t.Fatalf("guard without the execute bit: changed=%v err=%v", changed, err)
	}
	if statErr(hooks) == nil {
		t.Fatal("hooks.json must not be written when the launch is refused")
	}
	if err := os.Chmod(guard, 0700); err != nil {
		t.Fatal(err)
	}
	if changed, err := a.Install(t.Context(), nil); !changed || err != nil {
		t.Fatalf("with the guard in place: changed=%v err=%v", changed, err)
	}
	if err := os.Chmod(filepath.Join(filepath.Dir(guard), "agy-hook.sh"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Install(t.Context(), nil); err != nil {
		t.Fatalf("the dispatcher is rewritten executable on every install: %v", err)
	}
}

func TestRemoteAgyPreflightsBothMergedFiles(t *testing.T) {
	for _, file := range []string{"hooks", "settings", "normal"} {
		t.Run(file, func(t *testing.T) {
			s, r := newInstallShell(t)
			hooks := s.home + "/.gemini/config/hooks.json"
			settings := s.home + "/.gemini/antigravity-cli/settings.json"
			writeRemoteGuard(t, s.home, 0700)
			if file == "hooks" {
				writeFixture(t, hooks, growJSON(`{"extra":true}`))
			}
			if file == "settings" {
				writeFixture(t, settings, growJSON(`{"extra":true}`))
			}
			a := RemoteAgy{Remote: r}
			changed, err := a.Install(t.Context(), nil)
			if file == "normal" {
				if !changed || err != nil || !strings.Contains(fixtureContents(t, hooks), "SessionStart") || statErr(settings) == nil {
					t.Fatalf("install=%v err=%v", changed, err)
				}
				if changed, err = a.Install(t.Context(), nil); changed || err != nil {
					t.Fatalf("retry=%v err=%v", changed, err)
				}
				return
			}
			if file == "settings" {
				if !changed || err != nil || fixtureContents(t, settings) != growJSON(`{"extra":true}`) {
					t.Fatalf("a settings.json without our status line is left alone: changed=%v err=%v", changed, err)
				}
				return
			}
			if changed || err == nil || !strings.Contains(err.Error(), "read limit") || s.writes != 0 {
				t.Fatalf("changed=%v err=%v writes=%d", changed, err, s.writes)
			}
		})
	}
}

func codexFixture(t *testing.T, s *installShell) (string, string, string, string) {
	t.Helper()
	hooks, config := remoteHooksAndConfig(s.home)
	command := hosts.SHQuote(s.home + "/root/" + CodexHookSH)
	stop, err := codexhook.MergeHooksJSON("", command)
	if err != nil {
		t.Fatal(err)
	}
	text, _, err := codexhook.TrustEdit("# original\n", codexhook.StateKey(hooks, "stop", stop.GroupIndex), codexhook.TrustHash("stop", command))
	if err != nil {
		t.Fatal(err)
	}
	return hooks, config, *stop.MergedJSON, text
}

func TestRemoteCodexPreflightsOnlyTrustedObservations(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted bool
	}{
		{"hooks", true}, {"config", true}, {"invalid", true}, {"hooks", false}, {"invalid", false},
	} {
		t.Run(tc.name+map[bool]string{true: "-trusted", false: "-untrusted"}[tc.trusted], func(t *testing.T) {
			s, r := newInstallShell(t)
			hooks, config, h, c := codexFixture(t, s)
			if !tc.trusted {
				c = "# not trusted\n"
			}
			switch tc.name {
			case "hooks":
				h = growJSON(h)
			case "config":
				c += "#" + strings.Repeat("x", remoteReadLimit-len(c)-80) + "\n"
			case "invalid":
				h = strings.Replace(h, `"Stop":`, `"SessionStart":false,"Stop":`, 1)
			}
			writeFixture(t, hooks, h)
			writeFixture(t, config, c)
			ok, err := (RemoteCodex{Remote: r}).Install(t.Context(), s.home, "root")
			if tc.trusted {
				if ok || err == nil || s.writes != 0 || tc.name != "invalid" && !strings.Contains(err.Error(), "read limit") {
					t.Fatalf("installed=%v err=%v writes=%d", ok, err, s.writes)
				}
			} else if ok || err != nil || s.writes != 1 || fixtureContents(t, s.home+"/root/"+CodexHookSH) == "" {
				t.Fatalf("installed=%v err=%v writes=%d", ok, err, s.writes)
			}
			if fixtureContents(t, hooks) != h || fixtureContents(t, config) != c {
				t.Fatal("settings changed")
			}
		})
	}
}

func TestRemoteCodexRechecksStopTrustDuringInstall(t *testing.T) {
	for _, when := range []string{"dispatcher", "backup", "retry", "hook-write"} {
		t.Run(when, func(t *testing.T) {
			s, r := newInstallShell(t)
			hooks, config, h, c := codexFixture(t, s)
			writeFixture(t, hooks, h)
			writeFixture(t, config, c)
			hash := codexhook.TrustHash("stop", hosts.SHQuote(s.home+"/root/"+CodexHookSH))
			var revoked string
			s.before = func(script string) error {
				if revoked != "" {
					return nil
				}
				var trigger bool
				switch when {
				case "dispatcher":
					trigger = strings.Contains(script, "AM_CODEX_DISPATCH_OK")
				case "backup":
					trigger = strings.Contains(script, "am-observe-bak")
				case "retry":
					trigger = strings.Contains(script, "AM_UPDATE_OK")
				case "hook-write":
					trigger = strings.Contains(script, "AM_UPDATE_OK") && strings.Contains(script, "F="+hosts.SHQuote(hooks)+"\n")
				}
				if trigger {
					current := fixtureContents(t, config)
					revoked = strings.Replace(current, hash, "revoked", 1)
					if revoked == current {
						t.Fatal("Stop trust was not present")
					}
					writeFixture(t, config, revoked)
				}
				return nil
			}
			ok, err := (RemoteCodex{Remote: r}).Install(t.Context(), s.home, "root")
			if revoked == "" || ok || err == nil || fixtureContents(t, hooks) != h || fixtureContents(t, config) != revoked || when == "dispatcher" && s.writes != 1 {
				t.Fatalf("revoked=%v installed=%v err=%v writes=%d", revoked != "", ok, err, s.writes)
			}
		})
	}
}

func TestRemoteCodexRetryKeepsOriginalBackup(t *testing.T) {
	s, r := newInstallShell(t)
	hooks, config, h, c := codexFixture(t, s)
	writeFixture(t, hooks, h)
	writeFixture(t, config, c)
	interrupted := errors.New("interrupted")
	s.before = func(script string) error {
		if strings.Contains(script, "AM_UPDATE_OK") && strings.Contains(script, "F="+hosts.SHQuote(hooks)+"\n") {
			return interrupted
		}
		return nil
	}
	cli := RemoteCodex{Remote: r}
	if _, err := cli.Install(t.Context(), s.home, "root"); !errors.Is(err, interrupted) || fixtureContents(t, config) == c || fixtureContents(t, hooks) != h {
		t.Fatalf("expected interruption after trust update: %v", err)
	}
	s.before = nil
	if ok, err := cli.Install(t.Context(), s.home, "root"); err != nil || !ok || !strings.Contains(fixtureContents(t, hooks), "UserPromptSubmit") {
		t.Fatalf("retry=%v err=%v", ok, err)
	}
	backups, err := filepath.Glob(config + ".am-observe-bak-*")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range backups {
		if fixtureContents(t, p) == c {
			return
		}
	}
	t.Fatal("original backup was lost")
}

func statErr(path string) error {
	_, err := os.Stat(path)
	return err
}
