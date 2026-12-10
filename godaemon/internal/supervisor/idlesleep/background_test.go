package idlesleep

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const psWithBackgroundBuild = `  900     1  4000 /opt/homebrew/bin/herdr --session w168
 1000   900  8000 -zsh
 1010  1000 900000 /Users/me/.local/bin/claude
 1020  1010  3000 /bin/bash -c cd /repo && bun run build && cargo build --release
 1030  1020 500000 /Users/me/.cargo/bin/cargo build --release
`

const psIdleWithMCP = `  900     1  4000 /opt/homebrew/bin/herdr --session w168
 1000   900  8000 -zsh
 1010  1000 900000 /Users/me/.local/bin/claude
 1040  1010 120000 node /Users/me/.claude/mcp/docs-server.js
 1050  1010  90000 /usr/bin/python3 /Users/me/.claude/plugins/thing.py
`

func TestBackgroundBuildUnderThePaneIsSeenButMCPServersAreNot(t *testing.T) {
	found, ok := BackgroundProcs(psWithBackgroundBuild, 1000)
	if !ok || len(found) != 2 {
		t.Fatalf("%v %v", found, ok)
	}
	if !slices.ContainsFunc(found, func(a string) bool { return strings.Contains(a, "bun run build") }) ||
		!slices.ContainsFunc(found, func(a string) bool { return strings.Contains(a, "cargo build --release") }) {
		t.Fatalf("%v", found)
	}
	if got, ok := BackgroundProcs(psIdleWithMCP, 1000); !ok || got == nil || len(got) != 0 {
		t.Fatalf("MCP is not background work: %v %v", got, ok)
	}
	if _, ok := BackgroundProcs(psWithBackgroundBuild, 4242); ok {
		t.Fatal("missing shell is unknown")
	}
	if _, ok := BackgroundProcs("", 1000); ok {
		t.Fatal("empty tree is unknown")
	}
}

func TestOnlyAnAffirmativeNoBackgroundWorkCountsAsNone(t *testing.T) {
	if w := judgeBackground("", errors.New("ssh: timed out"), 1000); w.Kind != BackgroundUnknown || !strings.Contains(w.Reason, "ssh: timed out") {
		t.Fatalf("%+v", w)
	}
	if w := judgeBackground(psWithBackgroundBuild, nil, 4242); w.Kind != BackgroundUnknown {
		t.Fatalf("%+v", w)
	}
	if w := judgeBackground("", nil, 1000); w.Kind != BackgroundUnknown {
		t.Fatalf("%+v", w)
	}
	if w := judgeBackground(psIdleWithMCP, nil, 1000); w.Kind != BackgroundNone {
		t.Fatalf("%+v", w)
	}
	if w := judgeBackground(psWithBackgroundBuild, nil, 1000); w.Kind != BackgroundRunning || len(w.Procs) != 2 {
		t.Fatalf("%+v", w)
	}
}
