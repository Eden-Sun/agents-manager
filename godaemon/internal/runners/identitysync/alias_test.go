package identitysync

import (
	"testing"
)

func TestOnlyTheSevenNumberedAliasesOfEachKindAreSyncable(t *testing.T) {
	for _, name := range []string{"cc0", "cc6", "co0", "co1", "co6", "gk0", "gk6", "ag1", "ag6"} {
		if _, ok := syncableSpec(name); !ok {
			t.Errorf("%s should be syncable", name)
		}
	}
	for _, name := range []string{"ag0", "cc7", "lead", "cc", "cc10", "xx1", "CC1"} {
		if _, ok := syncableSpec(name); ok {
			t.Errorf("%s must not be syncable", name)
		}
	}
}

func TestNormalizeHomeWritesPathsRelativeToHome(t *testing.T) {
	cases := map[string]string{
		"/home/ubuntu/.claude-cc2": "$HOME/.claude-cc2",
		"/home/ubuntu":             "$HOME",
		"~/.claude-cc3":            "$HOME/.claude-cc3",
		"/home/ubuntux/.x":         "/home/ubuntux/.x",
		"$HOME/.claude-cc1":        "$HOME/.claude-cc1",
	}
	for in, want := range cases {
		if got := normalizeHome(in, "/home/ubuntu"); got != want {
			t.Errorf("normalizeHome(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAnAliasLineRoundTripsThroughTheProbeParser(t *testing.T) {
	env := map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/.claude-cc2"}
	line := aliasLine("cc2", env)
	if want := "alias cc2='CLAUDE_CONFIG_DIR=$HOME/.claude-cc2 claude'"; line != want {
		t.Fatalf("aliasLine = %q, want %q", line, want)
	}
	parsed := parseSyncAliases("AM_ALIAS "+line+"\n", "/home/ubuntu")
	if len(parsed) != 1 {
		t.Fatalf("parsed %d aliases, want 1", len(parsed))
	}
	if parsed[0].cfg.Name != "cc2" || parsed[0].cfg.Env["CLAUDE_CONFIG_DIR"] != "$HOME/.claude-cc2" {
		t.Fatalf("round trip lost the identity: %+v", parsed[0].cfg)
	}
	if got := aliasLine("cc0", map[string]string{}); got != "alias cc0='claude'" {
		t.Fatalf("aliasLine(cc0) = %q", got)
	}
}

func TestTheParserKeepsCodexAndClaudeFlagsNormalizesHomeAndDropsOtherNames(t *testing.T) {
	out := "AM_ALIAS alias co0='codex --dangerously-bypass-approvals-and-sandbox'\n" +
		"AM_ALIAS alias co1='CODEX_HOME=/home/ubuntu/.codex-co1 codex --dangerously-bypass-approvals-and-sandbox'\n" +
		"AM_ALIAS alias cc1='CLAUDE_CONFIG_DIR=$HOME/.claude-cc1 claude --dangerously-skip-permissions'\n" +
		"AM_ALIAS alias ag0='agy'\n" +
		"AM_ALIAS alias cc7='claude'\n" +
		"AM_ALIAS alias lead='claude'\n"
	parsed := parseSyncAliases(out, "/home/ubuntu")
	if len(parsed) != 3 {
		names := []string{}
		for _, p := range parsed {
			names = append(names, p.cfg.Name)
		}
		t.Fatalf("parsed %d aliases %v, want cc1 co0 co1 only", len(parsed), names)
	}
	byName := map[string]aliasIdentity{}
	for _, p := range parsed {
		byName[p.cfg.Name] = p
	}
	co0 := byName["co0"]
	if co0.cfg.Kind != "codex" || len(co0.cfg.Env) != 0 {
		t.Fatalf("co0 = %+v", co0.cfg)
	}
	if want := "alias co0='codex --dangerously-bypass-approvals-and-sandbox'"; co0.line != want {
		t.Fatalf("co0 line = %q, want %q", co0.line, want)
	}
	co1 := byName["co1"]
	if co1.cfg.Kind != "codex" || co1.cfg.Env["CODEX_HOME"] != "$HOME/.codex-co1" {
		t.Fatalf("co1 = %+v", co1.cfg)
	}
	if want := "alias co1='CODEX_HOME=$HOME/.codex-co1 codex --dangerously-bypass-approvals-and-sandbox'"; co1.line != want {
		t.Fatalf("co1 line = %q, want %q", co1.line, want)
	}
	cc1 := byName["cc1"]
	if cc1.cfg.Kind != "claude" || cc1.cfg.Env["CLAUDE_CONFIG_DIR"] != "$HOME/.claude-cc1" {
		t.Fatalf("cc1 = %+v", cc1.cfg)
	}
}
