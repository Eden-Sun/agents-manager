package identitysync

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"os"
	"os/exec"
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

func TestTheHelperPreservesOriginalBytesAndBackupsAcrossRetries(t *testing.T) {
	home := newFakeHome(t)
	rc := filepath.Join(home, ".bashrc")
	before := "# original \xff\r\nexport KEEP=1\r\n"
	if err := os.WriteFile(rc, []byte(before), 0o640); err != nil {
		t.Fatal(err)
	}
	first := runIdentityHelper(t, home, "/bin/bash", helperInput("alias cc3='claude'"))
	backup, ok := first["backup_path"].(string)
	if !ok {
		t.Fatalf("helper returned no backup: %v", first)
	}
	after, err := os.ReadFile(rc)
	if err != nil || string(after) != before+"alias cc3='claude'\n" {
		t.Fatalf("original bytes were changed: %q, %v", after, err)
	}
	again := runIdentityHelper(t, home, "/bin/bash", helperInput("alias cc3='claude'"))
	if again["backup_path"] != nil || firstResult(t, again)["status"] != "skipped" {
		t.Fatalf("retry changed the backup: %v", again)
	}
	original, err := os.ReadFile(backup)
	if err != nil || string(original) != before {
		t.Fatal("the backup does not contain the original bytes")
	}
}

func TestTheHelperRefusesAnIntermediateSymlink(t *testing.T) {
	for _, backup := range []bool{false, true} {
		home := newFakeHome(t)
		outside := t.TempDir()
		rc := filepath.Join(home, ".bashrc")
		before := "# original\n"
		if err := os.WriteFile(rc, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		link := ".config"
		input := helperInput("alias cc3='claude'")
		if !backup {
			link = "cc3"
			input = strings.Replace(input, "$HOME/cc3", "$HOME/cc3/child", 1)
		}
		if err := os.Symlink(outside, filepath.Join(home, link)); err != nil {
			t.Fatal(err)
		}
		doc := runIdentityHelper(t, home, "/bin/bash", input)
		if doc["error"] != "symlink" {
			t.Fatalf("intermediate symlink was accepted: %v", doc)
		}
		files, err := os.ReadDir(outside)
		if err != nil || len(files) != 0 {
			t.Fatalf("outside directory was modified: %v", err)
		}
		after, err := os.ReadFile(rc)
		if err != nil || string(after) != before {
			t.Fatal("rc was modified")
		}
	}
}

func TestTheHelperRefusesRCReplacementDuringSyntaxCheck(t *testing.T) {
	for _, exists := range []bool{false, true} {
		home := newFakeHome(t)
		rc := filepath.Join(home, ".bashrc")
		if exists {
			if err := os.WriteFile(rc, []byte("# original\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		checker := filepath.Join(t.TempDir(), "bash")
		script := "#!/bin/sh\nprintf '# inserted\\n' > \"$HOME/newrc\"\nmv \"$HOME/newrc\" \"$HOME/.bashrc\"\n"
		if err := os.WriteFile(checker, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		doc := runIdentityHelperWithPath(t, home, "/bin/bash", filepath.Dir(checker)+":/usr/bin:/bin", helperInput("alias cc3='claude'"))
		if doc["error"] != "rc_changed" {
			t.Fatalf("interleaved file was accepted: %v", doc)
		}
		after, err := os.ReadFile(rc)
		if err != nil || string(after) != "# inserted\n" {
			t.Fatal("the concurrent change was overwritten")
		}
	}
}

func TestTheHelperDoesNotReplaceAnRCThatAppearsAtCommit(t *testing.T) {
	home := newFakeHome(t)
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	wrapper := `import os, sys
def insert(event, args):
    if event in ("os.link", "os.rename") and args[1] == ".bashrc":
        with open(os.path.join(os.environ["HOME"], ".bashrc"), "xb") as target:
            target.write(b"# inserted\n")
sys.addaudithook(insert)
exec(compile(sys.argv[-1], "<helper>", "exec"))
`
	sh := "#!/bin/sh\nexec " + hosts.SHQuote(python) + " -I -c " + hosts.SHQuote(wrapper) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "python3"), []byte(sh), 0o700); err != nil {
		t.Fatal(err)
	}
	doc := runIdentityHelperWithPath(t, home, "/bin/bash", dir+":/usr/bin:/bin", helperInput("alias cc3='claude'"))
	if doc["error"] != "rc_changed" {
		t.Fatalf("interleaved file was accepted: %v", doc)
	}
	got, err := os.ReadFile(filepath.Join(home, ".bashrc"))
	if err != nil || string(got) != "# inserted\n" {
		t.Fatal("concurrent creation was overwritten")
	}
}

func TestTheHelperKeepsTheFirstBackupWhenACommitIsInterrupted(t *testing.T) {
	home := newFakeHome(t)
	rc := filepath.Join(home, ".bashrc")
	original := "# original\r\n"
	if err := os.WriteFile(rc, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	wrapper := `import errno, os, sys
def interrupt(event, args):
    if event == "os.rename" and args[1] == ".bashrc":
        raise OSError(errno.EINTR, "fixture")
sys.addaudithook(interrupt)
exec(compile(sys.argv[-1], "<helper>", "exec"))
`
	sh := "#!/bin/sh\nexec " + hosts.SHQuote(python) + " -I -c " + hosts.SHQuote(wrapper) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "python3"), []byte(sh), 0o700); err != nil {
		t.Fatal(err)
	}
	input := helperInput("alias cc3='claude'")
	result := runIdentityHelperWithPath(t, home, "/bin/bash", dir+":/usr/bin:/bin", input)
	if result["error"] != "io_error" {
		t.Fatalf("the injected interruption was missed: %v", result)
	}
	dir = filepath.Join(home, ".config", "agents-manager", "shell-alias-backups")
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("backup did not survive interruption: %v", err)
	}
	firstPath := filepath.Join(dir, entries[0].Name())
	first, err := os.Stat(firstPath)
	if err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(rc); err != nil || string(after) != original {
		t.Fatalf("failed commit changed the rc: %q %v", after, err)
	}
	result = runIdentityHelper(t, home, "/bin/bash", input)
	if firstResult(t, result)["status"] != "created" || result["backup_path"] == firstPath {
		t.Fatalf("retry did not create a distinct backup: %v", result)
	}
	again, err := os.Stat(firstPath)
	if err != nil || !os.SameFile(first, again) {
		t.Fatalf("first backup was replaced: %v", err)
	}
	if before, err := os.ReadFile(firstPath); err != nil || string(before) != original {
		t.Fatalf("first backup changed: %q %v", before, err)
	}
}
