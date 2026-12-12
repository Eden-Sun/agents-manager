package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadMissingFileIsEmptyConfig(t *testing.T) {
	if _, err := Load(t.TempDir()); err != nil {
		t.Fatalf("missing config.toml must not fail: %v", err)
	}
}

func TestLoadIgnoresUnknownFields(t *testing.T) {
	dir := t.TempDir()
	body := "[server]\nlisten = \"127.0.0.1:7788\"\nfuture_key = 1\n\n[unknown]\nx = true\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err != nil {
		t.Fatalf("unknown fields must be ignored: %v", err)
	}
}

func TestLoadRejectsInvalidToml(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("invalid TOML must be an error")
	}
}

func TestParseIdentityCarriesKindArgsEnvAndHost(t *testing.T) {
	body := "[[identities]]\nname = \"cc1\"\nkind = \"claude\"\nhost = \"m4p\"\nargs = [\"--model\", \"x\"]\n[identities.env]\nCLAUDE_CONFIG_DIR = \"$HOME/.cc1\"\n\n[[identities]]\nname = \"bare\"\nkind = \"\"\n"
	cfg, err := Parse([]byte(body))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(cfg.Identities) != 2 {
		t.Fatalf("identities = %d, want 2", len(cfg.Identities))
	}
	cc1 := cfg.Identities[0]
	if cc1.Name != "cc1" || cc1.Kind != "claude" || cc1.Host != "m4p" {
		t.Fatalf("cc1 = %+v", cc1)
	}
	if len(cc1.Args) != 2 || cc1.Args[0] != "--model" || cc1.Args[1] != "x" {
		t.Fatalf("cc1.Args = %v", cc1.Args)
	}
	if cc1.Env["CLAUDE_CONFIG_DIR"] != "$HOME/.cc1" {
		t.Fatalf("cc1.Env = %v", cc1.Env)
	}
	bare := cfg.Identities[1]
	if bare.Name != "bare" || bare.Host != "" || bare.Args != nil || bare.Env != nil {
		t.Fatalf("bare defaults = %+v, want zero values", bare)
	}
}

func TestExpandHome(t *testing.T) {
	const home = "/home/u"
	cases := map[string]string{
		"~":               "/home/u",
		"~/.codex":        "/home/u/.codex",
		"${HOME}/a":       "/home/u/a",
		"$HOME/a":         "/home/u/a",
		"$HOME":           "/home/u",
		"x$HOME":          "x/home/u",
		"$HOMEX/a":        "$HOMEX/a",
		"$HOME_x/a":       "$HOME_x/a",
		"~user/a":         "~user/a",
		"/abs/$HOME/b":    "/abs//home/u/b",
		"$HOME/a:$HOME/b": "/home/u/a:/home/u/b",
		"/abs/$HOME_LIKE": "/abs/$HOME_LIKE",
		"plain":           "plain",
		"":                "",
	}
	for in, want := range cases {
		if got := ExpandHome(in, home); got != want {
			t.Errorf("ExpandHome(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoadRejectsIdentityWithoutKindLikeRust(t *testing.T) {
	dir := t.TempDir()
	body := "[[identities]]\nname = \"cc1\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(dir)
	if err == nil {
		t.Fatal("identity without kind must fail config load")
	}
	if !strings.Contains(err.Error(), "missing field `kind`") || !strings.Contains(err.Error(), filepath.Join(dir, "config.toml")) {
		t.Fatalf("error = %v, want missing field `kind` with the config path", err)
	}
}

func TestParseRejectsIdentityWithoutNameLikeRust(t *testing.T) {
	for _, body := range []string{"[[identities]]\nkind = \"claude\"\n", "[[identities]]\n"} {
		if _, err := Parse([]byte(body)); err == nil || !strings.Contains(err.Error(), "missing field `name`") {
			t.Fatalf("%q: %v", body, err)
		}
	}
	if _, err := Parse([]byte("[[identities]]\nname = \"\"\nkind = \"\"\n")); err != nil {
		t.Fatalf("explicit empty values are accepted: %v", err)
	}
}

func TestParseRejectsAHostWithoutNameOrSSHLikeRust(t *testing.T) {
	for body, field := range map[string]string{
		"[[hosts]]\nssh = \"u@h\"\n":  "missing field `name`",
		"[[hosts]]\n":                 "missing field `name`",
		"[[hosts]]\nname = \"gpu\"\n": "missing field `ssh`",
		"[[hosts]]\nname = \"a\"\nssh = \"x\"\n[[hosts]]\nname = \"b\"\n": "missing field `ssh`",
	} {
		if _, err := Parse([]byte(body)); err == nil || !strings.Contains(err.Error(), field) {
			t.Fatalf("%q: %v", body, err)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[[hosts]]\nname = \"gpu\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "missing field `ssh`") {
		t.Fatalf("load must refuse it too: %v", err)
	}
	if _, err := Parse([]byte("[[hosts]]\nname = \"\"\nssh = \"\"\n")); err != nil {
		t.Fatalf("explicit empty values are accepted by serde: %v", err)
	}
}
