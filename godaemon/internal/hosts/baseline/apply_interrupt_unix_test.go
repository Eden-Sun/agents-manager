//go:build linux || darwin

package baseline

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runWithShim(t *testing.T, home, script, shimName, shimBody string) string {
	t.Helper()
	shimDir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(shimDir, shimName)
	if err := os.WriteFile(shim, []byte(shimBody), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "PATH=" + shimDir + ":/usr/bin:/bin"}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	_ = cmd.Run()
	return stdout.String()
}

const syncKillShim = "#!/bin/sh\nkill -KILL $PPID\n"

const mvKillAfterShim = "#!/bin/sh\nfor d in /bin /usr/bin; do if [ -x \"$d/mv\" ]; then \"$d/mv\" \"$@\"; break; fi; done\nkill -KILL $PPID\n"

func twoWrites() []KeyWrite {
	return []KeyWrite{
		hooksWrite(),
		{ID: "claude-default/settings.json", Token: "claude-default/settings.json", kind: writeFile, content: "{}\n", mode: "600"},
	}
}

func TestApplyKilledBetweenFilesLeavesWholeFilesAndRerunsToCompletion(t *testing.T) {
	home := newHome(t)
	orig := "approval_policy = \"on-request\"\n\n[features]\nother = 1\n"
	target := filepath.Join(home, ".codex", "config.toml")
	write(t, target, orig)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	id := NewBackupID()
	script, err := RenderApplySh(id, "rev1", twoWrites())
	if err != nil {
		t.Fatal(err)
	}
	out := runWithShim(t, home, script, "mv", mvKillAfterShim)
	if strings.Contains(out, "AM_BA end") {
		t.Fatalf("the shim must kill the script between files:\n%s", out)
	}
	now, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	want := "approval_policy = \"on-request\"\n\n[features]\nhooks = true\nother = 1\n"
	if string(now) != want {
		t.Fatalf("the first file must be whole new content:\n%s", now)
	}
	if _, err := os.Stat(settings); !os.IsNotExist(err) {
		t.Fatalf("the second file must still be in its old (absent) state, stat err=%v", err)
	}
	noTempLeftovers(t, home)

	rerun, err := RenderApplySh(NewBackupID(), "rev1", twoWrites())
	if err != nil {
		t.Fatal(err)
	}
	run, ok := ParseApply(runScript(t, home, rerun), twoWrites())
	if !ok || len(run.Outcomes) != 2 || run.Outcomes[0].Result != Present || run.Outcomes[1].Result != Applied {
		t.Fatalf("rerun after the kill must complete the remaining file: %+v ok=%v", run, ok)
	}
	if created, err := os.ReadFile(settings); err != nil || string(created) != "{}\n" {
		t.Fatalf("settings=%q err=%v", created, err)
	}
	noTempLeftovers(t, home)

	rscript, err := RenderRestoreSh(id)
	if err != nil {
		t.Fatal(err)
	}
	rrun, ok := ParseRestore(runScript(t, home, rscript))
	if !ok || len(rrun.Files) != 1 || rrun.Files[0].File != "codex/config.toml" || rrun.Files[0].Result != "restored" {
		t.Fatalf("restore of the killed run's backup: %+v ok=%v", rrun, ok)
	}
	if back, _ := os.ReadFile(target); string(back) != orig {
		t.Fatalf("restore must bring back the exact bytes:\n%s", back)
	}
}

func TestApplyKilledAfterBackupBeforeMoveKeepsOldFileAndUsableBackup(t *testing.T) {
	home := newHome(t)
	orig := "approval_policy = \"on-request\"\n\n[features]\nother = 1\n"
	target := filepath.Join(home, ".codex", "config.toml")
	write(t, target, orig)
	writes := []KeyWrite{hooksWrite()}
	id := NewBackupID()
	script, err := RenderApplySh(id, "rev1", writes)
	if err != nil {
		t.Fatal(err)
	}
	out := runWithShim(t, home, script, "sync", syncKillShim)
	if strings.Contains(out, "AM_BA end") {
		t.Fatalf("the shim must kill the script after the backup:\n%s", out)
	}
	now, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(now) != orig {
		t.Fatalf("the file must still be the whole old content:\n%s", now)
	}
	bdir := filepath.Join(home, ".config", "agents-manager", "baseline-backup", id)
	saved, err := os.ReadFile(filepath.Join(bdir, "files", "1"))
	if err != nil || string(saved) != orig {
		t.Fatalf("the backup taken before the kill must hold the original bytes: %q err=%v", saved, err)
	}

	rscript, err := RenderRestoreSh(id)
	if err != nil {
		t.Fatal(err)
	}
	rrun, ok := ParseRestore(runScript(t, home, rscript))
	if !ok || len(rrun.Files) != 1 || rrun.Files[0].Result != "restored" {
		t.Fatalf("restore after the kill: %+v ok=%v", rrun, ok)
	}
	if back, _ := os.ReadFile(target); string(back) != orig {
		t.Fatalf("restore must bring back the exact bytes:\n%s", back)
	}

	rerun, err := RenderApplySh(NewBackupID(), "rev1", writes)
	if err != nil {
		t.Fatal(err)
	}
	run, ok := ParseApply(runScript(t, home, rerun), writes)
	if !ok || len(run.Outcomes) != 1 || run.Outcomes[0].Result != Applied {
		t.Fatalf("the next run must redo and complete the apply: %+v ok=%v", run, ok)
	}
	want := "approval_policy = \"on-request\"\n\n[features]\nhooks = true\nother = 1\n"
	if applied, _ := os.ReadFile(target); string(applied) != want {
		t.Fatalf("after the redo the file must be whole new content:\n%s", applied)
	}
}
