//go:build linux || darwin

package baseline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hooksWrite() KeyWrite {
	return KeyWrite{ID: "codex.config.toml:features.hooks", Token: "codex/config.toml", kind: writeToml, table: "features", key: "hooks", literal: "true"}
}

func modeOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func noTempLeftovers(t *testing.T, home string) {
	t.Helper()
	err := filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".am-baseline.") {
			t.Errorf("temp file left behind: %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestApplyBacksUpBeforeWritingAndKeepsMode(t *testing.T) {
	home := newHome(t)
	orig := "approval_policy = \"on-request\"\n\n[features]\nother = 1\n\n[mcp_servers.x]\ncommand = \"y\"\n"
	target := filepath.Join(home, ".codex", "config.toml")
	write(t, target, orig)
	if err := os.Chmod(target, 0o640); err != nil {
		t.Fatal(err)
	}
	writes := []KeyWrite{hooksWrite()}
	id := NewBackupID()
	script, err := RenderApplySh(id, "rev1", writes)
	if err != nil {
		t.Fatal(err)
	}
	run, ok := ParseApply(runScript(t, home, script), writes)
	if !ok || !run.BackupWritten || run.Error != "" || len(run.Outcomes) != 1 || run.Outcomes[0].Result != Applied {
		t.Fatalf("run=%+v ok=%v", run, ok)
	}
	now, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	want := "approval_policy = \"on-request\"\n\n[features]\nhooks = true\nother = 1\n\n[mcp_servers.x]\ncommand = \"y\"\n"
	if string(now) != want {
		t.Fatalf("applied file:\n%s", now)
	}
	if got := modeOf(t, target); got != 0o640 {
		t.Fatalf("mode after apply = %o, want 640", got)
	}
	root := filepath.Join(home, ".config", "agents-manager", "baseline-backup")
	bdir := filepath.Join(root, id)
	if got := modeOf(t, root); got != 0o700 {
		t.Fatalf("backup root mode = %o, want 700", got)
	}
	if got := modeOf(t, bdir); got != 0o700 {
		t.Fatalf("backup dir mode = %o, want 700", got)
	}
	if got := modeOf(t, filepath.Join(bdir, "files")); got != 0o700 {
		t.Fatalf("backup files mode = %o, want 700", got)
	}
	if got := modeOf(t, filepath.Join(bdir, "manifest")); got != 0o600 {
		t.Fatalf("manifest mode = %o, want 600", got)
	}
	if got := modeOf(t, filepath.Join(bdir, "files", "1")); got != 0o600 {
		t.Fatalf("backup file mode = %o, want 600", got)
	}
	manifest, err := os.ReadFile(filepath.Join(bdir, "manifest"))
	if err != nil {
		t.Fatal(err)
	}
	if string(manifest) != "am-baseline-backup 1\nid "+id+"\nplan_rev rev1\nfile 1 1 640 codex/config.toml\n" {
		t.Fatalf("manifest:\n%s", manifest)
	}
	saved, err := os.ReadFile(filepath.Join(bdir, "files", "1"))
	if err != nil {
		t.Fatal(err)
	}
	if string(saved) != orig {
		t.Fatalf("backup must hold the pre-apply bytes:\n%s", saved)
	}
	noTempLeftovers(t, home)

	script2, err := RenderApplySh(NewBackupID(), "rev1", writes)
	if err != nil {
		t.Fatal(err)
	}
	run2, ok := ParseApply(runScript(t, home, script2), writes)
	if !ok || run2.BackupWritten || len(run2.Outcomes) != 1 || run2.Outcomes[0].Result != Present {
		t.Fatalf("second apply must report present without a new backup: %+v ok=%v", run2, ok)
	}
	if after, _ := os.ReadFile(target); string(after) != want {
		t.Fatalf("second apply changed the file:\n%s", after)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != id {
		t.Fatalf("backups=%v, want only %s", entries, id)
	}
	noTempLeftovers(t, home)
}

func TestRestoreBringsBackExactBytesModeAndDeletesCreatedFiles(t *testing.T) {
	home := newHome(t)
	orig := "# c\r\napproval_policy = \"x\"\n[features]\nother = true\n"
	target := filepath.Join(home, ".codex", "config.toml")
	write(t, target, orig)
	if err := os.Chmod(target, 0o644); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	writes := []KeyWrite{
		hooksWrite(),
		{ID: "claude-default/settings.json", Token: "claude-default/settings.json", kind: writeFile, content: "{}\n", mode: "600"},
	}
	id := NewBackupID()
	script, err := RenderApplySh(id, "rev1", writes)
	if err != nil {
		t.Fatal(err)
	}
	run, ok := ParseApply(runScript(t, home, script), writes)
	if !ok || len(run.Outcomes) != 2 || run.Outcomes[0].Result != Applied || run.Outcomes[1].Result != Applied {
		t.Fatalf("run=%+v ok=%v", run, ok)
	}
	if _, err := os.Stat(settings); err != nil {
		t.Fatal("the created settings file must exist after apply: ", err)
	}

	rscript, err := RenderRestoreSh(id)
	if err != nil {
		t.Fatal(err)
	}
	rrun, ok := ParseRestore(runScript(t, home, rscript))
	if !ok || rrun.Error != "" || len(rrun.Files) != 2 {
		t.Fatalf("restore=%+v ok=%v", rrun, ok)
	}
	got := map[string]string{}
	for _, f := range rrun.Files {
		got[f.File] = f.Result
	}
	if got["codex/config.toml"] != "restored" || got["claude-default/settings.json"] != "deleted" {
		t.Fatalf("restore files=%v", rrun.Files)
	}
	now, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(now) != orig {
		t.Fatalf("restored bytes differ:\n%q", now)
	}
	if m := modeOf(t, target); m != 0o644 {
		t.Fatalf("restored mode = %o, want 644", m)
	}
	if _, err := os.Stat(settings); !os.IsNotExist(err) {
		t.Fatalf("a file created by apply must be deleted by restore, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "agents-manager", "baseline-backup", id, "manifest")); err != nil {
		t.Fatal("the backup itself must stay after restore: ", err)
	}
	noTempLeftovers(t, home)

	rscript2, err := RenderRestoreSh(NewBackupID())
	if err != nil {
		t.Fatal(err)
	}
	rrun2, ok := ParseRestore(runScript(t, home, rscript2))
	if !ok || rrun2.Error != "not_found" {
		t.Fatalf("unknown backup restore=%+v ok=%v", rrun2, ok)
	}
}
