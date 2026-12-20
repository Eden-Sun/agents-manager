package tools

import (
	"context"
	"runtime"
	"strings"
	"testing"
)

func TestProbeHeadExceptNilEqualsHead(t *testing.T) {
	t.Parallel()
	if got := ProbeHeadExcept(nil); got != probeHead {
		t.Fatal("empty disabled set must reproduce the original probe head byte for byte")
	}
}

func TestProbeHeadExceptSkipsKinds(t *testing.T) {
	t.Parallel()
	s := ProbeHeadExcept(map[string]bool{"muse": true, "agy": true})
	if !strings.Contains(s, "for k in claude codex grok; do") {
		t.Fatalf("loop must list only checked kinds:\n%.300s", s)
	}
	for _, banned := range []string{"AM_LOGIN muse", "muse/auth.json", "AM_LOGIN agy", "antigravity-oauth-token"} {
		if strings.Contains(s, banned) {
			t.Fatalf("disabled kind must not be probed (%s)", banned)
		}
	}
	for _, want := range []string{"AM_LOGIN claude", "AM_LOGIN codex", "AM_LOGIN grok"} {
		if !strings.Contains(s, want) {
			t.Fatalf("checked kind probe missing: %s", want)
		}
	}
	if !IsProbeScript(s) {
		t.Fatal("filtered script must still be recognized as a probe script")
	}
}

func TestDetectSkipsDisabledKindsInProbeAndIdentities(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX login-shell probe (/bin/sh) has no Windows equivalent; the local probe uses winenv")
	}
	t.Parallel()
	cfg := []Identity{
		{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/.claude-cc1"}},
		{Name: "mu1", Kind: "muse", Env: map[string]string{"XDG_CONFIG_HOME": "$HOME/.config"}},
	}
	exec := newScriptedExec(func(cmd string) string {
		if strings.Contains(cmd, "AM_IDENT_BEGIN") {
			return identOutBlock("cc1", `{"loggedIn": true}`)
		}
		return probeOut
	})
	auth := &fakeAuth{current: true, claimable: true, home: "/home/me"}
	d := localDeps(exec, auth, cfg)
	d.Disabled = func(_ context.Context, _, kind string) bool { return kind == "muse" || kind == "codex" }
	det, err := Detect(context.Background(), d, LocalHost, fence(LocalHost))
	if err != nil {
		t.Fatal(err)
	}
	if n := exec.ran("for k in claude codex grok agy muse; do"); n != 0 {
		t.Fatalf("full kind loop ran %d times with a kind disabled", n)
	}
	if n := exec.ran("for k in claude grok agy; do"); n != 1 {
		t.Fatalf("filtered loop ran %d times, want 1", n)
	}
	if _, ok := det.Tools.Identities["mu1"]; ok {
		t.Fatal("disabled kind identity must not be probed or published")
	}
	if _, ok := det.Tools.Identities["cc1"]; !ok {
		t.Fatal("checked kind identity must still be published")
	}
}
