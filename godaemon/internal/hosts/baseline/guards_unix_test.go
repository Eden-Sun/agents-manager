//go:build linux || darwin

package baseline

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	guardHooksID = "codex.config.toml:features.hooks"
	guardOrig    = "a = 1\n"
)

func guardID(n int) string {
	return fmt.Sprintf("20261024T12%04dZ-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c4", n)
}

func guardPlan(target string) Plan {
	if target == "codex/config.toml" {
		key := "features.hooks"
		return Plan{PlanRev: "rev1", Actions: []FixAction{{ID: guardHooksID, Action: MergeKey, Target: target, Key: &key, Value: true}}}
	}
	return Plan{PlanRev: "rev1", Actions: []FixAction{{ID: target, Action: WriteFile, Target: target}}}
}

func guardApply(t *testing.T, home, id, target string, run func(*testing.T, string, string) string) ApplyRun {
	t.Helper()
	p, _, ok := Prepare(guardPlan(target), nil, false)
	if !ok || len(p.Writes) != 1 {
		t.Fatalf("%+v", p)
	}
	script, err := RenderApplySh(id, "rev1", p.Writes)
	if err != nil {
		t.Fatal(err)
	}
	out, ok := ParseApply(run(t, home, script), p.Writes)
	if !ok {
		t.Fatal("套用腳本沒有結束標記")
	}
	return out
}

func guardRestore(t *testing.T, home, id string) RestoreRun {
	t.Helper()
	script, err := RenderRestoreSh(id)
	if err != nil {
		t.Fatal(err)
	}
	run, ok := ParseRestore(runScript(t, home, script))
	if !ok {
		t.Fatal("還原腳本沒有結束標記")
	}
	return run
}

func guardRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func guardLink(t *testing.T, to, at string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(to, at); err != nil {
		t.Fatal(err)
	}
}

func guardNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestAnExistingTemplateFileIsNeverOverwritten(t *testing.T) {
	const target = "claude:cc1/RTK.md"
	values, err := ShippedValues()
	if err != nil {
		t.Fatal(err)
	}
	home := newHome(t)
	file := filepath.Join(home, ".claude-cc1/RTK.md")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if run := guardApply(t, home, guardID(1), target, runScript); run.Outcomes[0].Result != Applied || !run.BackupWritten {
		t.Fatalf("%+v", run)
	}
	if guardRead(t, file) != values.Templates["RTK.md"].Content || modeOf(t, file) != 0o600 {
		t.Error("補上的檔與宣告檔不同")
	}
	write(t, file, "mine\n")
	if run := guardApply(t, home, guardID(2), target, runScript); run.Outcomes[0].Result != Present || run.BackupWritten {
		t.Errorf("已存在的檔：%+v", run)
	}
	if got := guardRead(t, file); got != "mine\n" {
		t.Errorf("使用者的檔被改成 %q", got)
	}

	home = newHome(t)
	file = filepath.Join(home, ".claude-cc1/RTK.md")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	late := func(t *testing.T, home, script string) string {
		return runWithShim(t, home, script, "sync", "#!/bin/sh\necho mine > \"$HOME/.claude-cc1/RTK.md\"\n")
	}
	if run := guardApply(t, home, guardID(1), target, late); run.Outcomes[0].Result != Present {
		t.Errorf("換檔前才出現的檔：%+v", run)
	}
	if got := guardRead(t, file); got != "mine\n" {
		t.Errorf("換檔前才出現的檔被改成 %q", got)
	}
	noTempLeftovers(t, home)
}

func TestApplyNeverWritesThroughASymlink(t *testing.T) {
	const agy = "agy/rtk-rewrite"
	for _, tc := range []struct{ name, target, outside, link, to string }{
		{"codex 檔", "codex/config.toml", "outside/config.toml", ".codex/config.toml", "outside/config.toml"},
		{"codex 目錄", "codex/config.toml", "elsewhere/config.toml", ".codex", "elsewhere"},
		{"模板檔指到不存在的地方", "claude:cc7/CLAUDE.md", "elsewhere/keep", ".claude-cc7/CLAUDE.md", "elsewhere/CLAUDE.md"},
		{"模板目錄", "claude:cc7/CLAUDE.md", "elsewhere/keep", ".claude-cc7", "elsewhere"},
		{"agy 檔", agy, "outside/agy-rtk", ".config/agents-manager/agy-rtk", "outside/agy-rtk"},
		{"agy 目錄", agy, "elsewhere/agy-rtk", ".config/agents-manager", "elsewhere"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := newHome(t)
			rtk := filepath.Join(home, ".local/bin/rtk")
			write(t, rtk, "#!/bin/sh\n")
			if err := os.Chmod(rtk, 0o755); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(home, tc.outside)
			write(t, outside, guardOrig)
			link := filepath.Join(home, tc.link)
			guardLink(t, filepath.Join(home, tc.to), link)
			before := guardNames(t, filepath.Dir(outside))
			run := guardApply(t, home, guardID(1), tc.target, runScript)
			if o := run.Outcomes[0]; o.Result != Skipped || o.Reason != "symlink" || run.BackupWritten {
				t.Errorf("%+v", run)
			}
			if got := guardRead(t, outside); got != guardOrig {
				t.Errorf("連結外的檔被改成 %q", got)
			}
			if after := guardNames(t, filepath.Dir(outside)); !slices.Equal(after, before) {
				t.Errorf("連結外多了檔案：%v", after)
			}
			if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink == 0 {
				t.Errorf("連結被換掉：%v %v", st, err)
			}
		})
	}
}

func TestApplyStopsWhenTheBackupRootIsASymlink(t *testing.T) {
	home := newHome(t)
	config := filepath.Join(home, ".codex/config.toml")
	write(t, config, guardOrig)
	outside := filepath.Join(home, "bk")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	guardLink(t, outside, filepath.Join(home, BackupRootRel))
	run := guardApply(t, home, guardID(1), "codex/config.toml", runScript)
	if run.Outcomes[0].Reason != "backup_failed" || run.Error != "backup_failed" || run.BackupWritten {
		t.Errorf("%+v", run)
	}
	if got := guardRead(t, config); got != guardOrig {
		t.Errorf("沒有備份卻改了檔：%q", got)
	}
	if names := guardNames(t, outside); len(names) != 0 {
		t.Errorf("寫進連結外：%v", names)
	}
}

func TestATemplateIsNotWrittenIntoAMissingIdentityDir(t *testing.T) {
	home := newHome(t)
	run := guardApply(t, home, guardID(1), "claude:cc7/CLAUDE.md", runScript)
	if o := run.Outcomes[0]; o.Result != Skipped || o.Reason != "dir_missing" || run.BackupWritten {
		t.Errorf("%+v", run)
	}
	if _, err := os.Lstat(filepath.Join(home, ".claude-cc7")); !os.IsNotExist(err) {
		t.Errorf("建了身份目錄：%v", err)
	}
}

func TestRestoreRejectsAnUntrustedManifestAsAWhole(t *testing.T) {
	const (
		modified = "features.hooks = true\n"
		header   = "am-baseline-backup 1\n"
		first    = "file 1 1 600 codex/config.toml\n"
		second   = "file 2 1 600 claude-cc1/settings.json\n"
	)
	id := guardID(1)
	for _, tc := range []struct {
		name, header, id, second, want string
		tweak                          func(t *testing.T, backup, home string)
	}{
		{name: "絕對路徑", second: "file 2 1 600 /etc/passwd\n"},
		{name: "上層路徑", second: "file 2 1 600 claude-cc1/../../.ssh/settings.json\n"},
		{name: "名單外的檔", second: "file 2 1 600 .ssh/id_rsa\n"},
		{name: "名單外的身份目錄", second: "file 2 1 600 claude-work/settings.json\n"},
		{name: "身份目錄裡名單外的檔", second: "file 2 1 600 claude-cc1/credentials.json\n"},
		{name: "檔頭不對", header: "am-baseline-backup 2\n"},
		{name: "別份的編號", id: guardID(3)},
		{name: "不認得的行", second: "exec rm -rf /\n"},
		{name: "權限不對", second: "file 2 1 7777 claude-cc1/settings.json\n"},
		{name: "重複", second: first},
		{name: "備份檔是連結", want: "symlink", tweak: func(t *testing.T, backup, home string) {
			write(t, filepath.Join(home, "secret"), "S")
			if err := os.Remove(filepath.Join(backup, "files/1")); err != nil {
				t.Fatal(err)
			}
			guardLink(t, filepath.Join(home, "secret"), filepath.Join(backup, "files/1"))
		}},
		{name: "目標是連結", want: "symlink", tweak: func(t *testing.T, _, home string) {
			write(t, filepath.Join(home, "t"), "T")
			guardLink(t, filepath.Join(home, "t"), filepath.Join(home, ".claude-cc1/settings.json"))
		}},
		{name: "目標目錄是連結", want: "symlink", tweak: func(t *testing.T, _, home string) {
			if err := os.Rename(filepath.Join(home, ".claude-cc1"), filepath.Join(home, "elsewhere")); err != nil {
				t.Fatal(err)
			}
			guardLink(t, filepath.Join(home, "elsewhere"), filepath.Join(home, ".claude-cc1"))
		}},
		{name: "清單是連結", want: "symlink", tweak: func(t *testing.T, backup, home string) {
			if err := os.Rename(filepath.Join(backup, "manifest"), filepath.Join(home, "m")); err != nil {
				t.Fatal(err)
			}
			guardLink(t, filepath.Join(home, "m"), filepath.Join(backup, "manifest"))
		}},
		{name: "備份根目錄是連結", want: "symlink", tweak: func(t *testing.T, backup, home string) {
			root := filepath.Dir(backup)
			if err := os.Rename(root, filepath.Join(home, "bk")); err != nil {
				t.Fatal(err)
			}
			guardLink(t, filepath.Join(home, "bk"), root)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := newHome(t)
			config := filepath.Join(home, ".codex/config.toml")
			write(t, config, modified)
			if err := os.MkdirAll(filepath.Join(home, ".claude-cc1"), 0o755); err != nil {
				t.Fatal(err)
			}
			backup := filepath.Join(home, BackupRootRel, id)
			write(t, filepath.Join(backup, "files/1"), "ORIGINAL\n")
			write(t, filepath.Join(backup, "files/2"), "{}\n")
			pick := func(v, fallback string) string {
				if v == "" {
					return fallback
				}
				return v
			}
			write(t, filepath.Join(backup, "manifest"), pick(tc.header, header)+"id "+pick(tc.id, id)+"\n"+first+pick(tc.second, second))
			if tc.tweak != nil {
				tc.tweak(t, backup, home)
			}
			run := guardRestore(t, home, id)
			if want := pick(tc.want, "manifest_invalid"); run.Error != want || len(run.Files) != 0 {
				t.Errorf("要 %s，得到 %+v", want, run)
			}
			if got := guardRead(t, config); got != modified {
				t.Errorf("整份被拒絕，前面的檔卻還原了：%q", got)
			}
			if _, err := os.Lstat(filepath.Join(home, ".ssh")); !os.IsNotExist(err) {
				t.Errorf("碰到名單外的位置：%v", err)
			}
		})
	}
}

func TestBackupsRotateToTheNewestTen(t *testing.T) {
	home := newHome(t)
	root := filepath.Join(home, BackupRootRel)
	if err := os.MkdirAll(filepath.Join(root, "keep-me"), 0o755); err != nil {
		t.Fatal(err)
	}
	var want []string
	for n := 1; n <= 12; n++ {
		write(t, filepath.Join(home, ".codex/config.toml"), guardOrig)
		if run := guardApply(t, home, guardID(n), "codex/config.toml", runScript); run.Outcomes[0].Result != Applied {
			t.Fatalf("%d：%+v", n, run)
		}
		if n > 2 {
			want = append(want, guardID(n))
		}
	}
	want = append(want, "keep-me")
	if got := guardNames(t, root); !slices.Equal(got, want) {
		t.Errorf("備份剩 %s", strings.Join(got, "\n"))
	}
}
