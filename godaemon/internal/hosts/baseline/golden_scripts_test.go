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

func TestGoldenApplyScriptCarriesEveryRustBlockVerbatim(t *testing.T) {
	t.Parallel()
	writes := []KeyWrite{
		{kind: writeFile, Token: "claude-default/statusline-command.sh", mode: "700", content: "echo hi\n"},
		{kind: writeInstall, tool: "rtk", command: "install-rtk"},
		{kind: writeAgyRTK},
	}
	out, err := RenderApplySh(NewBackupID(), "rev1", writes)
	if err != nil {
		t.Fatal(err)
	}
	golden := map[string]string{
		"COMMON_SH":     goldenRustLiteral(t, "COMMON_SH"),
		"APPLY_SH":      strings.ReplaceAll(goldenRustLiteral(t, "APPLY_SH"), "__AM_TOML_AWK__", goldenRustLiteral(t, "TOML_AWK")),
		"AGY_RTK_SH":    goldenRustLiteral(t, "AGY_RTK_SH"),
		"FILE_SH":       goldenRustLiteral(t, "FILE_SH"),
		"INSTALL_SH":    goldenRustLiteral(t, "INSTALL_SH"),
		"APPLY_TAIL_SH": strings.ReplaceAll(goldenRustLiteral(t, "APPLY_TAIL_SH"), "__AM_KEEP__", "10"),
		"file line":     "ba_file 0 'claude-default/statusline-command.sh' '700' <<'AM_TPL_EOF'\necho hi\nAM_TPL_EOF\n",
	}
	for name, want := range golden {
		if !strings.Contains(out, want) {
			t.Fatalf("apply script lacks the Rust %s block", name)
		}
	}
}

func TestGoldenRestoreScriptIsTheCommonBlockThenTheIdThenTheRestoreBlock(t *testing.T) {
	t.Parallel()
	id := NewBackupID()
	out, err := RenderRestoreSh(id)
	if err != nil {
		t.Fatal(err)
	}
	want := goldenRustLiteral(t, "COMMON_SH") + "br_id='" + id + "'\n" + goldenRustLiteral(t, "RESTORE_SH")
	if out != want {
		t.Fatalf("restore script differs from the Rust composition (got %d bytes, want %d)", len(out), len(want))
	}
}

func TestGoldenBackupListScriptIsTheCommonBlockThenTheListBlock(t *testing.T) {
	t.Parallel()
	want := goldenRustLiteral(t, "COMMON_SH") + goldenRustLiteral(t, "LIST_BACKUPS_SH")
	if got := RenderBackupListSh(); got != want {
		t.Fatalf("backup list script differs from the Rust composition (got %d bytes, want %d)", len(got), len(want))
	}
}
