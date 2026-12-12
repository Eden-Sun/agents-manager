package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDetectionDoesNotUseHostlessFallbackForRejectedAliases(t *testing.T) {
	host := "fixture-remote"
	auth := &fakeAuth{current: true, claimable: true, home: "/home/fixture"}
	exec := newScriptedExec(func(cmd string) string {
		if strings.Contains(cmd, "AM_IDENT_BEGIN") {
			return ""
		}
		return probeOut + "AM_PATH codex /opt/bin/codex\nAM_ALIAS_BLOCKED cc1\nAM_ALIAS_BLOCKED co1\nAM_ALIAS_BLOCKED cc3\nAM_ALIAS_END\n"
	})
	d := localDeps(exec, auth, []Identity{
		{Name: "cc1", Kind: "claude", Env: map[string]string{"TOKEN": "FAKE_HOSTLESS_VALUE"}},
		{Name: "co1", Kind: "codex", Env: map[string]string{"TOKEN": "FAKE_HOSTLESS_VALUE"}},
		{Name: "cc2", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/.cc2"}},
		{Name: "cc3", Kind: "claude", Host: host, Env: map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/.cc3"}},
	})
	result, err := Detect(context.Background(), d, host, fence(host))
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := result.Tools.Identities["cc1"]; exists {
		t.Error("rejected Claude alias resolved to the hostless identity")
	}
	if _, exists := result.Tools.Identities["co1"]; exists {
		t.Error("rejected Codex alias resolved to the hostless identity")
	}
	if _, exists := result.Tools.Identities["cc2"]; !exists {
		t.Error("unrelated hostless identity was removed")
	}
	if _, exists := result.Tools.Identities["cc3"]; !exists {
		t.Error("identity explicitly configured for the remote host was removed")
	}
	if exec.ran("FAKE_HOSTLESS_VALUE") != 0 {
		t.Error("an unsafe identity reached the remote probe")
	}
}

func TestDetectionWithoutPythonRetainsToolsAndRejectedAliases(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	shell := filepath.Join(home, "login")
	writeExec(t, shell, "#!/bin/sh\ncase \"$2\" in alias) printf \"alias cc1='claude'\\n\";; esac\n")
	writeExec(t, filepath.Join(bin, "claude"), "#!/bin/sh\nprintf '9.8.7\\n'\n")
	for _, name := range []string{"tail", "head", "tr", "date"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	host := "fixture-remote"
	auth := &fakeAuth{current: true, claimable: true, home: home}
	f := fence(host)
	d := localDeps(newShellExec(t, shell, bin, home), auth, []Identity{
		{Name: "cc1", Kind: "claude", Env: map[string]string{"TOKEN": "FAKE_HOSTLESS_VALUE"}},
	})
	if !d.Cache.Publish(ctx, auth, host, HostTools{UnsyncableAliases: []string{"cc1"}}, f) {
		t.Fatal("could not seed the earlier refusal")
	}
	result, err := Detect(ctx, d, host, f)
	if err != nil {
		t.Fatalf("tool detection failed with alias sanitizer unavailable: %v", err)
	}
	claude := result.Tools.Tools["claude"]
	if !claude.Installed || !eqStr(claude.Path, strp(filepath.Join(bin, "claude"))) ||
		!eqStr(claude.Version, strp("9.8.7")) || !eqBool(claude.LoggedIn, boolp(true)) {
		t.Fatalf("tool metadata missing: %+v", claude)
	}
	if !slices.Equal(result.Tools.UnsyncableAliases, []string{"cc1"}) || aliasProbeComplete(result.ProbeOut) {
		t.Fatal("the incomplete alias probe discarded the earlier refusal")
	}
	if _, exists := result.Tools.Identities["cc1"]; exists {
		t.Fatal("the incomplete probe revived a rejected identity")
	}
	if _, ok := d.Cache.PollAliases(ctx, auth, d.Exec, f); ok {
		t.Fatal("the incomplete alias poll was reported as successful")
	}
}
