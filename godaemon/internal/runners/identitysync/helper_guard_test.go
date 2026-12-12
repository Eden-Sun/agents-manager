package identitysync

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func helperInput(aliasLine string) string {
	return `{"items":[{"name":"cc3","alias_line":` + jsonString(aliasLine) + `,"dirs":["$HOME/cc3"]}]}`
}

func jsonString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func TestTheHelperRefusesASymlinkedRCAndTouchesNothing(t *testing.T) {
	home := newFakeHome(t)
	real := filepath.Join(home, "real-rc")
	if err := os.WriteFile(real, []byte("export KEEP=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(home, ".bashrc")
	if err := os.Symlink(real, rc); err != nil {
		t.Fatal(err)
	}
	doc := runIdentityHelper(t, home, "/bin/bash", helperInput("alias cc3='CLAUDE_CONFIG_DIR=$HOME/cc3 claude'"))
	if doc["error"] != "symlink" {
		t.Fatalf("reply = %v, want symlink", doc)
	}
	if fi, err := os.Lstat(rc); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the rc symlink was replaced: %v", err)
	}
	if got, _ := os.ReadFile(real); string(got) != "export KEEP=1\n" {
		t.Fatalf("the symlink target changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(home, "cc3")); err == nil {
		t.Fatal("a directory was created before the refusal")
	}
}

func TestTheHelperRefusesASymlinkedDirectoryAndLeavesRCAlone(t *testing.T) {
	home := newFakeHome(t)
	elsewhere := filepath.Join(home, "elsewhere")
	if err := os.Mkdir(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(home, "cc3")); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(home, ".bashrc")
	before := "export KEEP=1\n"
	if err := os.WriteFile(rc, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	doc := runIdentityHelper(t, home, "/bin/bash", helperInput("alias cc3='CLAUDE_CONFIG_DIR=$HOME/cc3 claude'"))
	if doc["error"] != "symlink" {
		t.Fatalf("reply = %v, want symlink", doc)
	}
	if got, _ := os.ReadFile(rc); string(got) != before {
		t.Fatalf("the rc changed after a refused directory: %q", got)
	}
}

func TestTheHelperRejectsAnAliasThatFailsTheSyntaxCheckAndChangesNoFile(t *testing.T) {
	for _, line := range []string{
		"alias cc3='CLAUDE_CONFIG_DIR=$HOME/cc3 claude",
		"alias cc3='CLAUDE_CONFIG_DIR=$HOME/it's claude'",
	} {
		home := newFakeHome(t)
		rc := filepath.Join(home, ".bashrc")
		before := "export KEEP=1\n"
		if err := os.WriteFile(rc, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		doc := runIdentityHelper(t, home, "/bin/bash", helperInput(line))
		if doc["error"] != "syntax_check_failed" {
			t.Fatalf("%s: reply = %v, want syntax_check_failed", line, doc)
		}
		if got, _ := os.ReadFile(rc); string(got) != before {
			t.Fatalf("%s: rc changed: %q", line, got)
		}
		if matches, _ := filepath.Glob(filepath.Join(home, ".am-rc-*")); len(matches) != 0 {
			t.Fatalf("%s: a temporary rc was left behind: %v", line, matches)
		}
	}
}

func TestTheHelperKeepsTheRCsOwnPermissionsOnASuccessfulWrite(t *testing.T) {
	home := newFakeHome(t)
	rc := filepath.Join(home, ".bashrc")
	if err := os.WriteFile(rc, []byte("export KEEP=1\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(rc, 0o640); err != nil {
		t.Fatal(err)
	}
	doc := runIdentityHelper(t, home, "/bin/bash", helperInput("alias cc3='CLAUDE_CONFIG_DIR=$HOME/cc3 claude'"))
	if doc["error"] != nil {
		t.Fatalf("reply = %v", doc)
	}
	fi, err := os.Stat(rc)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %o, want 640", fi.Mode().Perm())
	}
	if got, _ := os.ReadFile(rc); !strings.Contains(string(got), "alias cc3=") {
		t.Fatalf("alias not appended: %q", got)
	}
}
