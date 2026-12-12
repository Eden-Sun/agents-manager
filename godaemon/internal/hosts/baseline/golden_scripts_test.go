package baseline

import (
	"os"
	"strings"
	"testing"
)

const rustHostBaselineApply = "../../../../crates/am-base/src/host_baseline/apply.rs"

func goldenRustLiteral(t *testing.T, name string) string {
	t.Helper()
	src, err := os.ReadFile(rustHostBaselineApply)
	if err != nil {
		t.Fatal(err)
	}
	head := "const " + name + ": &str = r#\""
	i := strings.Index(string(src), head)
	if i < 0 {
		t.Fatalf("no Rust literal %s", name)
	}
	rest := string(src)[i+len(head):]
	j := strings.Index(rest, "\"#;")
	if j < 0 {
		t.Fatalf("unterminated Rust literal %s", name)
	}
	return rest[:j]
}

func goldenBackupCommon(t *testing.T) string {
	t.Helper()
	list := macVerifyBackupListScript(t)
	common, found := strings.CutSuffix(list, goldenRustLiteral(t, "LIST_BACKUPS_SH"))
	if !found || common == "" {
		t.Fatal("Mac verifier backup list does not contain the common and list blocks")
	}
	return common
}

func goldenApply(t *testing.T, id string, blocks []string, lines string) string {
	t.Helper()
	apply := strings.ReplaceAll(goldenRustLiteral(t, "APPLY_SH"), "__AM_TOML_AWK__", goldenRustLiteral(t, "TOML_AWK"))
	tail := strings.ReplaceAll(goldenRustLiteral(t, "APPLY_TAIL_SH"), "__AM_KEEP__", "10")
	var s strings.Builder
	s.WriteString(goldenBackupCommon(t))
	s.WriteString("ba_id='" + id + "'\nba_rev='rev1'\n")
	s.WriteString(apply)
	for _, b := range blocks {
		s.WriteString(goldenRustLiteral(t, b))
	}
	s.WriteString(lines)
	s.WriteString(tail)
	return s.String()
}

func TestGoldenApplyScriptIsTheGoCompositionExactly(t *testing.T) {
	t.Parallel()
	id := NewBackupID()
	writes := []KeyWrite{
		{kind: writeFile, Token: "claude-default/statusline-command.sh", mode: "700", content: "echo hi\n"},
		{kind: writeInstall, tool: "rtk", command: "install-rtk"},
		{kind: writeAgyRTK},
	}
	out, err := RenderApplySh(id, "rev1", writes)
	if err != nil {
		t.Fatal(err)
	}
	want := goldenApply(t, id, []string{"AGY_RTK_SH", "FILE_SH", "INSTALL_SH"},
		"ba_file 0 'claude-default/statusline-command.sh' '700' <<'AM_TPL_EOF'\necho hi\nAM_TPL_EOF\n"+
			"ba_install 1 'rtk' 'install-rtk'\n"+
			"ba_agy_rtk 2\n")
	if out != want {
		t.Fatalf("apply script differs from the Go composition (got %d bytes, want %d)", len(out), len(want))
	}
}

func TestGoldenApplyScriptForATomlWriteIsExact(t *testing.T) {
	t.Parallel()
	id := NewBackupID()
	out, err := RenderApplySh(id, "rev1", []KeyWrite{{kind: writeToml, Token: "codex/config.toml", table: "features", key: "rtk", literal: "true"}})
	if err != nil {
		t.Fatal(err)
	}
	want := goldenApply(t, id, nil, "ba_one 0 'codex/config.toml' toml 'features' 'rtk' 'true'\n")
	if out != want {
		t.Fatalf("toml apply script differs from the Go composition (got %d bytes, want %d)", len(out), len(want))
	}
}

func TestGoldenApplyScriptForAJsonWriteIsExact(t *testing.T) {
	t.Parallel()
	id := NewBackupID()
	out, err := RenderApplySh(id, "rev1", []KeyWrite{{kind: writeJSON, Token: "claude-default/settings.json", key: "env.AM_FAKE_KEY", literal: `"fake"`}})
	if err != nil {
		t.Fatal(err)
	}
	want := goldenApply(t, id, nil, "ba_one 0 'claude-default/settings.json' json 'env.AM_FAKE_KEY' '\"fake\"'\n")
	if out != want {
		t.Fatalf("json apply script differs from the Go composition (got %d bytes, want %d)", len(out), len(want))
	}
}

func TestGoldenRestoreScriptIsTheCommonBlockThenTheIdThenTheRestoreBlock(t *testing.T) {
	t.Parallel()
	id := NewBackupID()
	out, err := RenderRestoreSh(id)
	if err != nil {
		t.Fatal(err)
	}
	want := goldenBackupCommon(t) + "br_id='" + id + "'\n" + goldenRustLiteral(t, "RESTORE_SH")
	if out != want {
		t.Fatalf("restore script differs from the Go composition (got %d bytes, want %d)", len(out), len(want))
	}
}

func TestGoldenBackupListScriptIsTheCommonBlockThenTheListBlock(t *testing.T) {
	t.Parallel()
	want := goldenBackupCommon(t) + goldenRustLiteral(t, "LIST_BACKUPS_SH")
	if got := RenderBackupListSh(); got != want {
		t.Fatalf("backup list script differs from the Go composition (got %d bytes, want %d)", len(got), len(want))
	}
}
