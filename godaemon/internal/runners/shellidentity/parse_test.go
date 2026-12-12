package shellidentity

import (
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func textFile(text string) *workerFile {
	return &workerFile{Text: &text, Regular: true, Mode: 0o600, UID: uint32(os.Geteuid()), Nlink: 1}
}

func snap(shell string, files map[string]*workerFile) *snapshot {
	return &snapshot{Home: "/fake", Shell: shell, HomeUID: uint32(os.Geteuid()), Files: files}
}

func reasonOf(t *testing.T, err error) string {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("not an LcError: %v", err)
	}
	reason, _ := lc.Body["reason"].(string)
	return reason
}

func TestLocalBashAndM4pZshCandidatesAreStrictAndBytePreserving(t *testing.T) {
	bashBody := "CLAUDE_CONFIG_DIR=$HOME/.claude-cc1 claude --dangerously-skip-permissions"
	original := "# keep\nexport PATH=\"$PATH:$HOME/tools\" # keep PATH comment\nexport PS1='\\u@\\h:\\w\\$ '\nalias ll='ls -alF' # keep alias comment\nalias gst=\"git status\" # keep double quote alias\nalias cc2='claude'\nalias cc1='" + bashBody + "'\n"
	bash := snap("/bin/bash", map[string]*workerFile{
		"bash_profile": textFile("# login\nexport PATH=\"$PATH:$HOME/bin\"\nif [ -f \"$HOME/.bashrc\" ]; then\n  . \"$HOME/.bashrc\"\nfi\n"),
		"bashrc":       textFile(original),
		"bash_aliases": nil,
	})
	got, err := sourceCandidate(bash, "cc1", "alias cc1='"+bashBody+"'\n", "local")
	if err != nil {
		t.Fatal(err)
	}
	if got.Profile != "bashrc" || got.Original != original || got.Replacement != strings.Replace(original, "alias cc1='"+bashBody+"'\n", "", 1) {
		t.Fatalf("unrelated assignments and aliases keep their exact bytes: %q", got.Replacement)
	}

	zshBody := "CLAUDE_CONFIG_DIR=$HOME/.claude-cc2 claude --dangerously-skip-permissions"
	zsh := snap("/bin/zsh", map[string]*workerFile{
		"zshenv": textFile("# empty\n"), "zprofile": nil, "zlogin": nil,
		"zshrc": textFile("alias cc2='" + zshBody + "'\n"),
	})
	got, err = sourceCandidate(zsh, "cc2", "cc2='"+zshBody+"'\n", "m4p")
	if err != nil || got.Profile != "zshrc" || got.Replacement != "" {
		t.Fatalf("%+v %v", got, err)
	}

	crlf := snap("/bin/zsh", map[string]*workerFile{"zshrc": textFile("# a\r\nalias cc2='claude'\r\nalias ll='ls'")})
	got, err = sourceCandidate(crlf, "cc2", "cc2=claude\n", "m4p")
	if err != nil || got.Replacement != "# a\r\nalias ll='ls'" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestDuplicateGeneratedOrUnverifiableSourceIsRefused(t *testing.T) {
	files := func(rc string) map[string]*workerFile {
		return map[string]*workerFile{"bash_profile": textFile(". \"$HOME/.bashrc\"\n"), "bashrc": textFile(rc), "bash_aliases": nil}
	}
	_, err := sourceCandidate(snap("/bin/bash", files("alias cc0='claude'\nalias cc0='claude --foo'\n")), "cc0", "alias cc0='claude --foo'\n", "local")
	if err == nil || reasonOf(t, err) != "alias_definition_duplicate" {
		t.Fatalf("%v", err)
	}
	if _, err := sourceCandidate(snap("/bin/bash", files("for n in cc0; do alias $n='claude'; done\n")), "cc0", "alias cc0='claude'\n", "local"); err == nil {
		t.Fatal("generated aliases are refused")
	}
	if _, err := sourceCandidate(snap("/bin/bash", files("alias cc0=\"claude\"\n")), "cc0", "alias cc0='claude'\n", "local"); err == nil {
		t.Fatal("non-target static aliases may be preserved, but target grammar stays single-quoted and strict")
	}
}

func TestEveryRefusalOfTheSourceCandidateNamesItsReason(t *testing.T) {
	profile := ". \"$HOME/.bashrc\"\n"
	bash := func(edit func(m map[string]*workerFile)) *snapshot {
		m := map[string]*workerFile{"bash_profile": textFile(profile), "bashrc": textFile("alias cc0='claude'\n")}
		edit(m)
		return snap("/bin/bash", m)
	}
	unsafe := textFile("alias cc0='claude'\n")
	unsafe.Mode = 0o666
	noText := &workerFile{Regular: true, Mode: 0o600, UID: uint32(os.Geteuid()), Nlink: 1}
	for name, c := range map[string]struct {
		s      *snapshot
		probe  string
		reason string
	}{
		"relative shell":    {snap("bash", nil), "", "alias_source_unknown"},
		"other shell":       {snap("/bin/fish", nil), "", "alias_source_unknown"},
		"no login file":     {snap("/bin/bash", map[string]*workerFile{"bashrc": textFile("")}), "", "alias_source_unknown"},
		"unsafe login file": {bash(func(m map[string]*workerFile) { m["bash_profile"] = unsafe }), "", "alias_source_unknown"},
		"unreadable login":  {bash(func(m map[string]*workerFile) { m["bash_profile"] = noText }), "", "alias_definition_unsupported"},
		"profile runs code": {bash(func(m map[string]*workerFile) { m["bash_profile"] = textFile(profile + "eval x\n") }), "", "alias_definition_unsupported"},
		"no bashrc source":  {bash(func(m map[string]*workerFile) { m["bash_profile"] = textFile("# nothing\n") }), "", "alias_source_unknown"},
		"two sources":       {bash(func(m map[string]*workerFile) { m["bash_profile"] = textFile(profile + profile) }), "", "alias_source_unknown"},
		"open guard": {bash(func(m map[string]*workerFile) {
			m["bash_profile"] = textFile("if [ -f ~/.bashrc ]; then\n. ~/.bashrc\n")
		}), "", "alias_source_unknown"},
		"bash_aliases":        {bash(func(m map[string]*workerFile) { m["bash_aliases"] = textFile("") }), "", "alias_source_unknown"},
		"no bashrc":           {bash(func(m map[string]*workerFile) { delete(m, "bashrc") }), "", "alias_source_unknown"},
		"unsafe target":       {bash(func(m map[string]*workerFile) { m["bashrc"] = unsafe }), "", "alias_source_unknown"},
		"unreadable target":   {bash(func(m map[string]*workerFile) { m["bashrc"] = noText }), "", "alias_definition_unsupported"},
		"no definition":       {bash(func(m map[string]*workerFile) { m["bashrc"] = textFile("alias ll='ls'\n") }), "", "alias_source_unknown"},
		"probe silent":        {bash(func(map[string]*workerFile) {}), "", "alias_source_unknown"},
		"probe differs":       {bash(func(map[string]*workerFile) {}), "alias cc0='claude --x'\n", "identity_source_mismatch"},
		"probe duplicate":     {bash(func(map[string]*workerFile) {}), "alias cc0='claude'\ncc0=claude\n", "alias_definition_duplicate"},
		"probe not claude":    {bash(func(map[string]*workerFile) {}), "alias cc0='rm -rf /'\n", "alias_definition_unsupported"},
		"zsh login runs code": {snap("/bin/zsh", map[string]*workerFile{"zshenv": textFile("export X=1\n"), "zshrc": textFile("alias cc0='claude'\n")}), "", "alias_definition_unsupported"},
		"zsh unsafe login":    {snap("/bin/zsh", map[string]*workerFile{"zlogin": unsafe, "zshrc": textFile("alias cc0='claude'\n")}), "", "alias_source_unknown"},
		"zsh no rc":           {snap("/bin/zsh", map[string]*workerFile{}), "", "alias_source_unknown"},
	} {
		_, err := sourceCandidate(c.s, "cc0", c.probe, "h")
		if err == nil || reasonOf(t, err) != c.reason {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOnlyAnExplicitSameKindIdentityIsABotReference(t *testing.T) {
	cc0, cc1 := "cc0", "cc1"
	if explicitlyReferences("claude", nil, "cc0") || explicitlyReferences("claude", &cc1, "cc0") || explicitlyReferences("codex", &cc0, "cc0") || !explicitlyReferences("claude", &cc0, "cc0") {
		t.Fatal("only an explicit claude identity of the same name counts")
	}
}

func TestTheStartupFileGrammarIsANarrowAllowlist(t *testing.T) {
	for line, want := range map[string]bool{
		"export PATH=\"$PATH:$HOME/bin\"": true, "PATH=$HOME/bin:$PATH": true, "export LANG=en_US.UTF-8": true,
		"export LC_ALL='C'": true, "TERM=xterm-256color": true, "export PS1='\\u@\\h:\\w\\$ '": true,
		"export PATH=\"${HOME}/x:${PATH}\" # c": false, "export PATH=${HOME}/x:${PATH} # c": true,
		"export PATH=\"$(evil)\"": false, "export PATH=\"$OTHER\"": false, "export PATH=`x`": false,
		"export FOO=1": false, "export LC_=1": false, "export LC_all=1": false, "PATH": false,
		"export PATH=\"a;b\"": false, "export PATH=$HOME/$X": false, "export PATH=a b": false,
	} {
		if safeSettingLine(line) != want {
			t.Errorf("safeSettingLine(%q) != %v", line, want)
		}
	}
	for body, want := range map[string]bool{
		"claude": true, "/usr/local/bin/claude --x=1": true, "CLAUDE_CONFIG_DIR=$HOME/.c claude": true,
		"CLAUDE_CONFIG_DIR=$HOME claude": true, "CLAUDE_CONFIG_DIR=/a/b claude -p": true,
		"": false, "  ": false, "ls": false, "claude; rm": false, "CLAUDE_CONFIG_DIR= claude": false,
		"CLAUDE_CONFIG_DIR=$HOMEX/a claude": false, "CLAUDE_CONFIG_DIR=$HOME/$HOME claude": false,
		"CLAUDE_CONFIG_DIR=$HOME/.c": false, "claude $(x)": false, "claude 'a'": false, "notclaude": false,
	} {
		if validAliasBody(body) != want {
			t.Errorf("validAliasBody(%q) != %v", body, want)
		}
	}
	for line, want := range map[string]string{
		"alias a='x y' # c": "a|x y|'", "  alias _b=\"z\"": "_b|z|\"", "alias a=x": "", "alias 1a='x'": "", "alias a-b='x'": "",
		"alias a='x`y`'": "", "alias a=\"it's\"": "", "alias a='$(x)'": "", "alias a='": "", "a='x'": "", "alias a='x;y'": "",
	} {
		name, body, quote, ok := directAliasLine(line)
		got := ""
		if ok {
			got = name + "|" + body + "|" + string(quote)
		}
		if got != want {
			t.Errorf("directAliasLine(%q) = %q", line, got)
		}
	}
	for line, want := range map[string]string{"a # b": "a", "a#b": "a#b", "'a # b' # c": "'a # b'", "# x": "", "a \"# b": "a \"# b"} {
		if got := withoutShellComment(line); got != want {
			t.Errorf("withoutShellComment(%q) = %q", line, got)
		}
	}
	if got := outputLines("a\r\nb\n\nc\r"); len(got) != 4 || got[0] != "a" || got[2] != "" || got[3] != "c\r" {
		t.Fatalf("%q", got)
	}
	if digest("") != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatal("digest is sha256 hex")
	}
}

func rustSource(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestShellIdentityDeleteMatchesTheRustModuleVerbatim(t *testing.T) {
	raw := rustSource(t, "../../../../daemon/src/shell_identity_delete.rs")
	start := strings.Index(raw, "const HOST_WORKER: &str = r#\"") + len("const HOST_WORKER: &str = r#\"")
	end := strings.Index(raw, "\"#;")
	if start < 40 || end < start || raw[start:end] != hostWorker {
		t.Fatal("worker.py drifted from HOST_WORKER")
	}
	src := collapse(raw)
	for _, q := range []string{sqlRuntimeRef, sqlSupervisorRef, sqlRoleRef} {
		if !strings.Contains(src, `"`+collapse(q)+`"`) {
			t.Errorf("SQL drifted: %s", collapse(q))
		}
	}
	if !strings.Contains(collapse(rustSource(t, "../../../../crates/am-base/src/db.rs")), `"`+collapse(sqlLiveBotsOnHost)+`"`) {
		t.Error("live_bots_on_host drifted")
	}
	for _, s := range []string{
		`const HOST_IO_TIMEOUT: Duration = Duration::from_secs(20);`,
		`const PROBE_SENTINEL: &str = "` + probeSentinel + `";`,
		`format!("alias {name}; printf '%s\\n' '{PROBE_SENTINEL}'")`,
		`"HOME={} SHELL={} {} -lic {} 2>/dev/null"`,
		`Duration::from_secs(8), "shell alias probe"`,
		`ssh_exec_timeout(&command, Duration::from_secs(8))`,
		`format!("python3 -c {}", hosts::sh_quote(HOST_WORKER))`,
		`format!("{home}/.config/agents-manager/shell-alias-backups/{}-{}.bak", candidate.profile, &token[..32])`,
		`file.mode & 0o7022 == 0`,
		`b" \t$#._/-=:+,@%*?!~"`, `b" $._/:+~-"`, `b"_./:+~-"`, `b"$HOME/._-"`, `b"._/-=+"`,
		`"PATH"|"PS1"|"LANG"|"TERM"`,
		`["bash_profile", "bash_login", "profile"]`, `["zshenv", "zprofile", "zlogin"]`,
		`"error":"identity_reference_check_failed","reason":"identity_reference_check_failed"`,
		`"retryable":true,"retry_after_secs":10`,
		`"error":"not_found","reason":"host_not_found"`,
		`"warning":"external_editor_window"`,
		`IdentityRef::role(role)`, `ref_type: "supervisor_role"`, `ref_type: "runtime"`, `ref_type: "supervisor"`, `ref_type: "bot"`,
	} {
		if !strings.Contains(src, s) {
			t.Errorf("shell_identity_delete.rs drifted: %s", s)
		}
	}
	sentence := regexp.MustCompile(`"([A-Z][^"\\]{24,}\.)"`)
	seen := 0
	for _, file := range []string{"service.go", "parse.go"} {
		for _, m := range sentence.FindAllStringSubmatch(rustSource(t, file), -1) {
			seen++
			if !strings.Contains(src, `"`+m[1]+`"`) {
				t.Errorf("%s: message is not in the Rust module: %s", file, m[1])
			}
		}
	}
	if seen < 50 {
		t.Fatalf("only %d messages were compared", seen)
	}
	for _, reason := range []string{"source_unknown", "unsupported_zdotdir", "alias_missing", "alias_duplicate", "alias_value_mismatch", "file_changed", "backup_failed", "backup_mismatch", "candidate_changed", "syntax_check_failed", "commit_failed", "probe_failed", "alias_still_defined", "restore_conflict", "anything else"} {
		code, _ := workerReason(reason)
		if !strings.Contains(src, `("`+code+`", "`) {
			t.Errorf("reason %s maps to an unknown code %s", reason, code)
		}
	}
}
