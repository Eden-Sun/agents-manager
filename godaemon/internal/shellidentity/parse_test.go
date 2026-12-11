package shellidentity

import (
	"os"
	"strings"
	"testing"
)

func file(text string) *WorkerFile {
	return &WorkerFile{Text: &text, Regular: true, Mode: 0o600, UID: uint32(os.Geteuid()), Nlink: 1}
}


func TestLocalBashAndM4pZshCandidatesAreStrictAndBytePreserving(t *testing.T) {
	bashBody := "CLAUDE_CONFIG_DIR=$HOME/.claude-cc1 claude --dangerously-skip-permissions"
	originalBash := "# keep\nexport PATH=\"$PATH:$HOME/tools\" # keep PATH comment\nexport PS1='\\u@\\h:\\w\\$ '\nalias ll='ls -alF' # keep alias comment\nalias gst=\"git status\" # keep double quote alias\nalias cc2='claude'\nalias cc1='" + bashBody + "'\n"
	bash := Snapshot{Home: "/fake", Shell: "/bin/bash", HomeUID: uint32(os.Geteuid()), Files: map[string]*WorkerFile{
		"bash_profile": file("# login\nexport PATH=\"$PATH:$HOME/bin\"\nif [ -f \"$HOME/.bashrc\" ]; then\n  . \"$HOME/.bashrc\"\nfi\n"),
		"bashrc":       file(originalBash),
		"bash_aliases": nil,
	}}
	got, err := SourceCandidate(bash, "cc1", "alias cc1='"+bashBody+"'\n", "local")
	if err != nil {
		t.Fatalf("bash: %v", err.Body)
	}
	if got.Profile != "bashrc" {
		t.Fatalf("profile %q", got.Profile)
	}
	if want := strings.Replace(originalBash, "alias cc1='"+bashBody+"'\n", "", 1); got.Replacement != want {
		t.Fatalf("replacement mismatch:\n%q\n%q", got.Replacement, want)
	}

	zshBody := "CLAUDE_CONFIG_DIR=$HOME/.claude-cc2 claude --dangerously-skip-permissions"
	zsh := Snapshot{Home: "/fake", Shell: "/bin/zsh", HomeUID: uint32(os.Geteuid()), Files: map[string]*WorkerFile{
		"zshenv": file("# empty\n"), "zprofile": nil, "zlogin": nil,
		"zshrc": file("alias cc2='" + zshBody + "'\n"),
	}}
	zgot, zerr := SourceCandidate(zsh, "cc2", "cc2='"+zshBody+"'\n", "m4p")
	if zerr != nil || zgot.Profile != "zshrc" {
		t.Fatalf("zsh: %+v %v", zgot, zerr)
	}
}

func TestDuplicateGeneratedOrUnverifiableSourceIsRefused(t *testing.T) {
	mk := func(rc string) Snapshot {
		return Snapshot{Home: "/fake", Shell: "/bin/bash", HomeUID: uint32(os.Geteuid()), Files: map[string]*WorkerFile{
			"bash_profile": file(". \"$HOME/.bashrc\"\n"), "bashrc": file(rc), "bash_aliases": nil,
		}}
	}
	_, err := SourceCandidate(mk("alias cc0='claude'\nalias cc0='claude --foo'\n"), "cc0", "alias cc0='claude --foo'\n", "local")
	if err == nil || err.Body["reason"] != "alias_definition_duplicate" {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := SourceCandidate(mk("for n in cc0; do alias $n='claude'; done\n"), "cc0", "alias cc0='claude'\n", "local"); err == nil {
		t.Fatal("generated source must be refused")
	}
	if _, err := SourceCandidate(mk("alias cc0=\"claude\"\n"), "cc0", "alias cc0='claude'\n", "local"); err == nil {
		t.Fatal("target grammar stays single-quoted and strict")
	}
}

func TestOnlyAnExplicitSameKindIdentityIsABotReference(t *testing.T) {
	s := func(v string) *string { return &v }
	if ExplicitlyReferences("claude", nil, "cc0") || ExplicitlyReferences("claude", s("cc1"), "cc0") || ExplicitlyReferences("codex", s("cc0"), "cc0") {
		t.Fatal("unexpected reference")
	}
	if !ExplicitlyReferences("claude", s("cc0"), "cc0") {
		t.Fatal("explicit reference missed")
	}
}

func TestParseProbeBody(t *testing.T) {
	body := "CLAUDE_CONFIG_DIR=$HOME/.claude-cc0 claude --dangerously-skip-permissions"
	got, ok, err := ParseProbe("alias cc0='"+body+"'\n", "cc0", "local")
	if err != nil || !ok || got != body {
		t.Fatalf("%q %v %v", got, ok, err)
	}
	if _, _, err := ParseProbe("alias cc0='claude'\ncc0='claude'\n", "cc0", "local"); err == nil || err.Body["reason"] != "alias_definition_duplicate" {
		t.Fatalf("dup probe: %v", err)
	}
}

func TestWorkerReasonMapsUnknownToSourceUnknown(t *testing.T) {
	if c, _ := WorkerReason("nope"); c != "alias_source_unknown" {
		t.Fatal(c)
	}
	if c, _ := WorkerReason("restore_failed"); c != "alias_restore_conflict" {
		t.Fatal(c)
	}
}
