package tools

import (
	"reflect"
	"testing"
)

func TestReadsCCNAliasesOffTheShell(t *testing.T) {
	out := `
AM_PATH claude /opt/homebrew/bin/claude
AM_ALIAS cc='claude'
AM_ALIAS cc0='claude --dangerously-skip-permissions'
AM_ALIAS cc1='CLAUDE_CONFIG_DIR=$HOME/.claude-cc1 claude --dangerously-skip-permissions'
AM_ALIAS cc2='CLAUDE_CONFIG_DIR=$HOME/.claude-cc2 claude --dangerously-skip-permissions'
`
	ids := ParseShellIdentities(out)
	names := []string{}
	for _, i := range ids {
		names = append(names, i.Name)
	}
	if !reflect.DeepEqual(names, []string{"cc0", "cc1", "cc2"}) {
		t.Fatalf("names: %v", names)
	}
	if len(ids[0].Env) != 0 {
		t.Fatal("cc0 is the default account: no config dir")
	}
	if ids[1].Env["CLAUDE_CONFIG_DIR"] != "$HOME/.claude-cc1" || ids[2].Env["CLAUDE_CONFIG_DIR"] != "$HOME/.claude-cc2" {
		t.Fatalf("config dirs: %+v", ids)
	}
	for _, i := range ids {
		if len(i.Args) != 0 || i.Kind != "claude" {
			t.Fatalf("identity %+v", i)
		}
	}
	remote := "AM_ALIAS cc1='CLAUDE_CONFIG_DIR=$HOME/.claude-ccompany claude --dangerously-skip-permissions'"
	if got := ParseShellIdentities(remote)[0].Env["CLAUDE_CONFIG_DIR"]; got != "$HOME/.claude-ccompany" {
		t.Fatalf("remote cc1: %q", got)
	}
}

func TestIgnoresAliasesThatAreNotOurs(t *testing.T) {
	ids := ParseShellIdentities(`AM_ALIAS alias cc3="CLAUDE_CONFIG_DIR=~/.c3 claude"`)
	if len(ids) != 1 || ids[0].Env["CLAUDE_CONFIG_DIR"] != "~/.c3" {
		t.Fatalf("cc3 alias: %+v", ids)
	}
	for _, line := range []string{
		"AM_ALIAS cc1='CLAUDE_CONFIG_DIR=$HOME/.x codex'",
		"AM_ALIAS cc7='CLAUDE_CONFIG_DIR=$HOME/.x claude'",
		"AM_ALIAS ccx='CLAUDE_CONFIG_DIR=$HOME/.x claude'",
		"AM_ALIAS cc1='claude --settings CLAUDE_CONFIG_DIR=$HOME/.x'",
		"AM_ALIAS cc2='env CLAUDE_CONFIG_DIR=$HOME/.x claude'",
	} {
		if got := ParseShellIdentities(line); len(got) != 0 {
			t.Fatalf("should not make an identity from %q: %+v", line, got)
		}
	}
	ids = ParseShellIdentities("AM_ALIAS cc0='claude --dangerously-skip-permissions'")
	if len(ids) != 1 || len(ids[0].Env) != 0 {
		t.Fatalf("cc0: %+v", ids)
	}
	ids = ParseShellIdentities("AM_ALIAS cc1='CLAUDE_CONFIG_DIR=/a claude'\nAM_ALIAS cc1='CLAUDE_CONFIG_DIR=/b claude'")
	if ids[0].Env["CLAUDE_CONFIG_DIR"] != "/b" {
		t.Fatalf("last alias wins: %+v", ids)
	}
}

func TestDetectionAndStartSharePrecedence(t *testing.T) {
	c := func(name, host string) Identity { return Identity{Name: name, Kind: "claude", Host: host} }
	config := []Identity{c("cc1", ""), c("far", "mac_builder")}
	shell := []Identity{c("cc1", ""), c("cc2", "")}
	local := MergeIdentities(config, LocalHost, shell, true)
	got := sourcedNames(local)
	want := []string{"cc1:config", "cc2:shell"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("local: %v want %v", got, want)
	}
	remote := MergeIdentities(config, "mac_builder", shell, true)
	got = sourcedNames(remote)
	want = []string{"far:config", "cc1:shell", "cc2:shell"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("remote: %v want %v", got, want)
	}
}

func sourcedNames(list []SourcedIdentity) []string {
	var out []string
	for _, s := range list {
		out = append(out, s.Identity.Name+":"+s.Source)
	}
	return out
}

func TestRemoteCCNYieldsToUnknownShell(t *testing.T) {
	config := []Identity{{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/home/me/.claude-cc1"}}}
	got := MergeIdentities(config, "mac_builder", nil, false)
	if len(got) != 0 {
		t.Fatalf("hostless cc1 must not be applied before the host's shell is known: %v", sourcedNames(got))
	}
	got = MergeIdentities(config, "mac_builder", []Identity{{Name: "cc1", Kind: "claude"}}, true)
	if len(got) != 1 || got[0].Source != SourceShell {
		t.Fatalf("host's own cc1 must win over the hostless one: %+v", got)
	}
}

func TestUserIdentityNamedLikeBuiltinWins(t *testing.T) {
	mine := Identity{Name: "ag0", Kind: "agy", Env: map[string]string{"HOME": "/x"}}
	if out := WithBuiltinIdentities([]Identity{mine}); len(out) != 1 || out[0].Env["HOME"] != "/x" {
		t.Fatalf("user ag0 must win: %+v", out)
	}
	out := WithBuiltinIdentities(nil)
	if len(out) != 1 || out[0].Kind != "agy" || out[0].Name != "ag0" {
		t.Fatalf("builtin: %+v", out)
	}
}

func TestAgyDefaultAccountIsBuiltinIdentityAg0OnEveryHost(t *testing.T) {
	config := []Identity{{Name: "ag1", Kind: "agy", Env: map[string]string{"HOME": "$HOME/.agy-ag1"}}}
	for _, host := range []string{LocalHost, "m4p"} {
		list := IdentitiesForHost(config, host, nil, false)
		ag0, ok := IdentityForHost(list, AgyDefaultIdentity)
		if !ok || ag0.Kind != "agy" || len(ag0.Env) != 0 {
			t.Fatalf("%s ag0: %+v", host, ag0)
		}
		legacy, ok := IdentityForHost(list, "agy")
		if !ok || legacy.Kind != "agy" || len(legacy.Env) != 0 {
			t.Fatalf("%s legacy agy: %+v", host, legacy)
		}
	}
	list := IdentitiesForHost(config, LocalHost, nil, false)
	if n := countNamed(list, "ag0"); n != 1 {
		t.Fatalf("ag0 count %d", n)
	}
	if ag1, _ := IdentityForHost(list, "ag1"); ag1.Env["HOME"] != "$HOME/.agy-ag1" {
		t.Fatalf("ag1 home: %+v", ag1)
	}
	if _, ok := IdentityForHost(list, "ag9"); ok {
		t.Fatal("unknown name stays unknown")
	}
	if !IsBuiltinDefaultIdentity("agy", "ag0") || !IsBuiltinDefaultIdentity("agy", "agy") {
		t.Fatal("ag0 and legacy agy are the default")
	}
	if IsBuiltinDefaultIdentity("agy", "ag1") || IsBuiltinDefaultIdentity("claude", "ag0") {
		t.Fatal("ag1 and non-agy ag0 are not the default")
	}
}

func countNamed(list []Identity, name string) int {
	n := 0
	for _, i := range list {
		if i.Name == name {
			n++
		}
	}
	return n
}

func TestValidEnvName(t *testing.T) {
	for in, want := range map[string]bool{"OK_VAR": true, "bad name": false, "2BAD": false, "": false, "a-b": false} {
		if got := ValidEnvName(in); got != want {
			t.Fatalf("ValidEnvName(%q) = %v", in, got)
		}
	}
}

func TestExpandHome(t *testing.T) {
	cases := map[string]string{
		"~":                "/h",
		"~/.x":             "/h/.x",
		"${HOME}/a":        "/h/a",
		"$HOME/.codex-cx2": "/h/.codex-cx2",
		"$HOMEX/a":         "$HOMEX/a",
		"/abs/$HOME_LIKE":  "/abs/$HOME_LIKE",
		"plain":            "plain",
	}
	for in, want := range cases {
		if got := expandHome(in, "/h"); got != want {
			t.Fatalf("expandHome(%q) = %q, want %q", in, got, want)
		}
	}
}
