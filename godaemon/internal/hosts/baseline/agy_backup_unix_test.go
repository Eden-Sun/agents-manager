//go:build linux || darwin

package baseline

import (
	"os"
	"path/filepath"
	"testing"
)

const agyManifest = "am-baseline-backup 1\nid " + id1 + "\nplan_rev rev1\nfile 1 1 600 agy/rtk-rewrite\nfile 2 1 644 codex/config.toml\n"

func agyHome(t *testing.T, agyRTK, codex string) (home, agyFile, codexFile string) {
	t.Helper()
	home = newHome(t)
	agyFile = filepath.Join(home, ".config/agents-manager/agy-rtk")
	codexFile = filepath.Join(home, ".codex/config.toml")
	write(t, agyFile, agyRTK)
	if err := os.Chmod(agyFile, 0o600); err != nil {
		t.Fatal(err)
	}
	write(t, codexFile, codex)
	return home, agyFile, codexFile
}

func restoresAgyAndCodex(t *testing.T, home, agyFile, codexFile string) {
	t.Helper()
	list, ok := ParseBackupList(runScript(t, home, RenderBackupListSh()))
	if !ok || list.Skipped != 0 || len(list.Backups) != 1 || len(list.Backups[0].Files) != 2 || list.Backups[0].Files[0].File != "agy/rtk-rewrite" {
		t.Errorf("備份清單 = %+v %v", list, ok)
	}
	script, err := RenderRestoreSh(id1)
	if err != nil {
		t.Fatal(err)
	}
	run, ok := ParseRestore(runScript(t, home, script))
	if !ok || run.Error != "" || len(run.Files) != 2 || run.Files[0].Result != "restored" || run.Files[1].Result != "restored" {
		t.Errorf("還原 = %+v %v", run, ok)
	}
	for file, want := range map[string]string{agyFile: "/old/rtk\n", codexFile: "a = 1\n"} {
		if got, err := os.ReadFile(file); err != nil || string(got) != want {
			t.Errorf("%s = %q %v", file, got, err)
		}
	}
	if m := modeOf(t, agyFile); m != 0o600 {
		t.Errorf("agy 檔權限 = %o", m)
	}
	noTempLeftovers(t, home)
}

func TestAnApplyThatChangedAgyAndCodexRestoresBoth(t *testing.T) {
	home, agyFile, codexFile := agyHome(t, "/old/rtk\n", "a = 1\n")
	rtk := filepath.Join(home, ".local/bin/rtk")
	write(t, rtk, "#!/bin/sh\n")
	if err := os.Chmod(rtk, 0o755); err != nil {
		t.Fatal(err)
	}
	key := "features.hooks"
	p, _, ok := Prepare(Plan{Actions: []FixAction{
		{ID: "agy.rtk_rewrite", Action: WriteFile, Target: "agy/rtk-rewrite"},
		{ID: "codex.config.toml:features.hooks", Action: MergeKey, Target: "codex/config.toml", Key: &key, Value: true},
	}}, nil, false)
	if !ok {
		t.Fatal(p)
	}
	script, err := RenderApplySh(id1, "rev1", p.Writes)
	if err != nil {
		t.Fatal(err)
	}
	run, ok := ParseApply(runScript(t, home, script), p.Writes)
	if !ok || !run.BackupWritten || len(run.Outcomes) != 2 || run.Outcomes[0].Result != Applied || run.Outcomes[1].Result != Applied {
		t.Fatalf("%+v %v", run, ok)
	}
	if got, _ := os.ReadFile(agyFile); string(got) != rtk+"\n" {
		t.Fatalf("agy 檔 = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(home, BackupRootRel, id1, "manifest")); string(got) != agyManifest {
		t.Fatalf("manifest = %q", got)
	}
	restoresAgyAndCodex(t, home, agyFile, codexFile)
}

func TestABackupFromBeforeTheFixRestoresItsAgyFile(t *testing.T) {
	home, agyFile, codexFile := agyHome(t, "/new/rtk\n", "a = 1\nfeatures.hooks = true\n")
	backup := filepath.Join(home, BackupRootRel, id1)
	write(t, filepath.Join(backup, "files/1"), "/old/rtk\n")
	write(t, filepath.Join(backup, "files/2"), "a = 1\n")
	write(t, filepath.Join(backup, "manifest"), agyManifest)
	restoresAgyAndCodex(t, home, agyFile, codexFile)
}

func TestOnlyTheOneAgyTargetIsRestorable(t *testing.T) {
	for _, token := range []string{"agy/agy-rtk", "agy/rtk-rewrite/x", "agy/../rtk-rewrite", "agy/", "agy/rtk-rewritex", "/agy/rtk-rewrite"} {
		home, agyFile, _ := agyHome(t, "/new/rtk\n", "a = 1\n")
		backup := filepath.Join(home, BackupRootRel, id1)
		write(t, filepath.Join(backup, "files/1"), "evil\n")
		write(t, filepath.Join(backup, "manifest"), "am-baseline-backup 1\nid "+id1+"\nplan_rev rev1\nfile 1 1 600 "+token+"\n")
		script, err := RenderRestoreSh(id1)
		if err != nil {
			t.Fatal(err)
		}
		if run, ok := ParseRestore(runScript(t, home, script)); !ok || run.Error != "manifest_invalid" || len(run.Files) != 0 {
			t.Errorf("%s：%+v %v", token, run, ok)
		}
		if TokenOK(token) {
			t.Errorf("TokenOK 收下 %s", token)
		}
		if got, _ := os.ReadFile(agyFile); string(got) != "/new/rtk\n" {
			t.Errorf("%s：agy 檔被改成 %q", token, got)
		}
	}
}
