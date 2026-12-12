//go:build unix

package clihooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
)

func TestTrustAddsOnlyItsTrustEntriesKeepsEveryUserByteAndBacksUpOnce(t *testing.T) {
	e := newCodex(t)
	before := "# keep me\n[projects.\"/x\"]\ntrust_level = \"trusted\"\n"
	mustWrite(t, e.config(), before)
	if err := e.c.InstallAndTrustLocal(e.ctx, e.home, codexhook.PolicyBlock); err != nil {
		t.Fatal(err)
	}
	after := mustRead(t, e.config())
	if !strings.HasPrefix(after, before) {
		t.Fatalf("the user's own config bytes changed:\n%s", after)
	}
	added := strings.TrimPrefix(after, before)
	headers, hashes := 0, 0
	for _, line := range strings.Split(added, "\n") {
		switch {
		case line == "" || line == "[hooks.state]":
		case strings.HasPrefix(line, "[hooks.state.\""):
			headers++
		case strings.HasPrefix(line, "trusted_hash = \"sha256:"):
			hashes++
		default:
			t.Fatalf("a line that is not a trust entry was written: %q\n%s", line, added)
		}
	}
	if headers != 4 || hashes != 4 {
		t.Fatalf("trust entries = %d tables / %d hashes, want 4 (pre-tool guard, stop, session start, prompt submit):\n%s", headers, hashes, added)
	}
	if !strings.Contains(added, codexhook.TrustHash("stop", e.command)) {
		t.Fatalf("the stop hook trust hash is missing:\n%s", added)
	}
	backups, err := filepath.Glob(filepath.Join(e.home, "config.toml.am-bak-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want exactly one", backups)
	}
	if got, err := os.ReadFile(backups[0]); err != nil || string(got) != before {
		t.Fatalf("backup = %q (%v), want the config as it was before the trust", got, err)
	}
}

func TestAnUnknownCodexVersionInstallsTheGuardWithoutAnOnFailureBlock(t *testing.T) {
	e := newCodex(t)
	if err := e.c.InstallAndTrustLocal(e.ctx, e.home, codexhook.PolicyNone); err != nil {
		t.Fatal(err)
	}
	groups := path(readJSON(t, e.hooks()), "hooks", "PreToolUse").([]any)
	if v := path(groups, 0, "hooks", 0, "onFailure"); v != nil {
		t.Fatalf("onFailure = %v with no known version, want no failure policy", v)
	}
}
