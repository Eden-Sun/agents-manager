package setup

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func localHostOf(t *testing.T, h *harness) Host {
	t.Helper()
	hh, ok := h.hosts.Lookup(t.Context(), localHost)
	if !ok {
		t.Fatal("local host missing")
	}
	return hh
}

func seedDefaultClaudeConfig(t *testing.T, home string) string {
	t.Helper()
	def := filepath.Join(home, ".claude")
	write(t, filepath.Join(def, "rules", "global.md"), "global rule", 0o644)
	write(t, filepath.Join(def, "CLAUDE.md"), "global instructions", 0o644)
	return def
}

func assertPreserved(t *testing.T, configDir, def string) {
	t.Helper()
	link, err := os.Lstat(filepath.Join(configDir, "rules"))
	if err != nil {
		t.Fatal(err)
	}
	if link.Mode()&os.ModeSymlink == 0 {
		t.Fatal("rules must be a symlink")
	}
	target, err := os.Readlink(filepath.Join(configDir, "rules"))
	if err != nil {
		t.Fatal(err)
	}
	if target != filepath.Join(def, "rules") {
		t.Fatalf("rules -> %q, want %q", target, filepath.Join(def, "rules"))
	}
	if got := read(t, filepath.Join(configDir, "CLAUDE.md")); got != "@~/.claude/CLAUDE.md\n" {
		t.Fatalf("CLAUDE.md = %q, want the ~/.claude import", got)
	}
}

func TestPreserveDefaultClaudeConfigLocalCreatesLinkAndImport(t *testing.T) {
	h := newHarness(t, "")
	h.exec.handler = shellRun()
	def := seedDefaultClaudeConfig(t, h.home)
	configDir := filepath.Join(h.home, ".claude-cc1")
	h.preserveDefaultClaudeConfigLocal(t.Context(), localHostOf(t, h), configDir, h.home)
	assertPreserved(t, configDir, def)
	h.preserveDefaultClaudeConfigLocal(t.Context(), localHostOf(t, h), configDir, h.home)
	assertPreserved(t, configDir, def)
}

func TestPreserveDefaultClaudeConfigLocalLeavesExistingUntouched(t *testing.T) {
	h := newHarness(t, "")
	h.exec.handler = shellRun()
	seedDefaultClaudeConfig(t, h.home)
	configDir := filepath.Join(h.home, ".claude-cc1")
	write(t, filepath.Join(configDir, "rules", "own.md"), "own rule", 0o644)
	write(t, filepath.Join(configDir, "CLAUDE.md"), "own instructions\n", 0o644)
	h.preserveDefaultClaudeConfigLocal(t.Context(), localHostOf(t, h), configDir, h.home)
	if got := read(t, filepath.Join(configDir, "rules", "own.md")); got != "own rule" {
		t.Fatalf("own rules changed: %q", got)
	}
	if info, err := os.Lstat(filepath.Join(configDir, "rules")); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("existing rules dir must stay a real dir")
	}
	if got := read(t, filepath.Join(configDir, "CLAUDE.md")); got != "own instructions\n" {
		t.Fatalf("own CLAUDE.md changed: %q", got)
	}
}

func TestPreserveDefaultClaudeConfigLocalLeavesBrokenSymlinksUntouched(t *testing.T) {
	h := newHarness(t, "")
	h.exec.handler = shellRun()
	seedDefaultClaudeConfig(t, h.home)
	configDir := filepath.Join(h.home, ".claude-cc1")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(h.home, "no-such-rules"), filepath.Join(configDir, "rules")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(h.home, "no-such.md"), filepath.Join(configDir, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	h.preserveDefaultClaudeConfigLocal(t.Context(), localHostOf(t, h), configDir, h.home)
	if target, err := os.Readlink(filepath.Join(configDir, "rules")); err != nil || target != filepath.Join(h.home, "no-such-rules") {
		t.Fatalf("broken rules symlink changed: %q %v", target, err)
	}
	if target, err := os.Readlink(filepath.Join(configDir, "CLAUDE.md")); err != nil || target != filepath.Join(h.home, "no-such.md") {
		t.Fatalf("broken CLAUDE.md symlink changed: %q %v", target, err)
	}
}

func TestPreserveDefaultClaudeConfigLocalSkipsMissingSources(t *testing.T) {
	h := newHarness(t, "")
	h.exec.handler = shellRun()
	configDir := filepath.Join(h.home, ".claude-cc1")
	h.preserveDefaultClaudeConfigLocal(t.Context(), localHostOf(t, h), configDir, h.home)
	if _, err := os.Lstat(filepath.Join(configDir, "rules")); !os.IsNotExist(err) {
		t.Fatalf("rules must not be created without a source: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(configDir, "CLAUDE.md")); !os.IsNotExist(err) {
		t.Fatalf("CLAUDE.md must not be created without a source: %v", err)
	}
}

func TestPreserveDefaultClaudeConfigLeavesDefaultDirUntouched(t *testing.T) {
	h := newHarness(t, "")
	h.exec.handler = shellRun()
	def := seedDefaultClaudeConfig(t, h.home)
	h.preserveDefaultClaudeConfig(t.Context(), localHostOf(t, h), def, h.home)
	h.preserveDefaultClaudeConfig(t.Context(), localHostOf(t, h), def+"/", h.home)
	h.preserveDefaultClaudeConfig(t.Context(), localHostOf(t, h), "", h.home)
	if info, err := os.Lstat(filepath.Join(def, "rules")); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("default ~/.claude/rules must stay a real dir")
	}
	if got := read(t, filepath.Join(def, "CLAUDE.md")); got != "global instructions" {
		t.Fatalf("default CLAUDE.md changed: %q", got)
	}
}

func TestPaneEnvIdentityClaudeConfigDirPreservedLocal(t *testing.T) {
	h := newHarness(t, "")
	h.exec.handler = shellRun()
	def := seedDefaultClaudeConfig(t, h.home)
	configDir := filepath.Join(h.home, ".claude-cc1")
	h.Identities = func(_ context.Context, _ string) []tools.Identity {
		return []tools.Identity{{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/.claude-cc1"}}}
	}
	env := paneEnv(t, h, "claude", localHost, func(hb *harnessBot) { hb.Identity = ptr("cc1") })
	equal(t, env["CLAUDE_CONFIG_DIR"], configDir)
	assertPreserved(t, configDir, def)
}

func TestPaneEnvIdentityClaudeConfigDirPreservedRemote(t *testing.T) {
	h := newHarness(t, "")
	h.exec.handler = shellRun()
	remoteHome := filepath.Join(h.dir, "remote-home")
	if err := os.MkdirAll(remoteHome, 0o755); err != nil {
		t.Fatal(err)
	}
	h.hosts.homes["box"] = remoteHome
	def := seedDefaultClaudeConfig(t, remoteHome)
	configDir := filepath.Join(remoteHome, ".claude-cc1")
	h.Identities = func(_ context.Context, _ string) []tools.Identity {
		return []tools.Identity{{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/.claude-cc1"}}}
	}
	env := paneEnv(t, h, "claude", "box", func(hb *harnessBot) { hb.Identity = ptr("cc1") })
	equal(t, env["CLAUDE_CONFIG_DIR"], configDir)
	assertPreserved(t, configDir, def)
	if _, err := os.Lstat(filepath.Join(h.home, ".claude-cc1")); !os.IsNotExist(err) {
		t.Fatal("remote bot must not create the config dir on the local host")
	}
}

func TestClaudeMetaPaneEnvPreservesDefaultClaudeConfig(t *testing.T) {
	h, _ := claudeMetaHarness(t)
	def := seedDefaultClaudeConfig(t, h.home)
	managed := filepath.Join(h.home, ".claude-meta-api")
	paneEnv(t, h, "muse-claude", localHost, func(hb *harnessBot) { hb.Model = ptr(muse.APIModelID) })
	assertPreserved(t, managed, def)
}
