package baseline

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

const id1 = "20261024T120000Z-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c4"

func idN(n int) string {
	return fmt.Sprintf("20261024T12%04dZ-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c4", n)
}

func TestBackupListParserRejectsUnallowlistedNamesAndUnknownActions(t *testing.T) {
	header := "AM_BK begin\nAM_BK backup " + id1 + "\n"
	for _, out := range []string{
		header + "AM_BK file /etc/passwd overwrite\nAM_BK skipped 0\nAM_BK end\n",
		header + "AM_BK file codex/config.toml execute\nAM_BK skipped 0\nAM_BK end\n",
		header + "AM_BK file codex/config.toml overwrite\nAM_BK end\n",
		header + "AM_BK file codex/config.toml overwrite\nAM_BK file codex/config.toml delete\nAM_BK skipped 0\nAM_BK end\n",
		header + "AM_BK file codex/config.toml overwrite\nAM_BK skipped x\nAM_BK end\n",
		header + "AM_BK file codex/config.toml overwrite\nAM_BK skipped -1\nAM_BK end\n",
		header + "AM_BK file codex/config.toml overwrite\nAM_BK surprise\nAM_BK skipped 0\nAM_BK end\n",
		header + "AM_BK\nAM_BK skipped 0\nAM_BK end\n",
		header + "AM_BK file codex/config.toml overwrite\nAM_BK skipped 0\n",
	} {
		if got, ok := ParseBackupList(out); ok {
			t.Fatalf("%q => %+v", out, got)
		}
	}
}

func TestBackupListParserCountsSortsDedupsAndCaps(t *testing.T) {
	var b strings.Builder
	b.WriteString("noise from a login shell\nAM_BK begin\n")
	b.WriteString("AM_BK file codex/config.toml overwrite\n")
	for n := 0; n < KeepBackups+2; n++ {
		fmt.Fprintf(&b, "AM_BK backup %s\r\nAM_BK file codex/config.toml overwrite\n", idN(n))
	}
	fmt.Fprintf(&b, "AM_BK backup %s\nAM_BK file claude-cc2/CLAUDE.md delete\n", idN(KeepBackups+1))
	b.WriteString("AM_BK backup not-an-id\nAM_BK file codex/config.toml overwrite\n")
	fmt.Fprintf(&b, "AM_BK backup %s\n", idN(99))
	b.WriteString("AM_BK skipped 3  \nAM_BK end \t\n")
	got, ok := ParseBackupList(b.String())
	if !ok {
		t.Fatal("parse failed")
	}
	if got.Skipped != 5 {
		t.Fatalf("protocol 3 + bad id + empty backup: %d", got.Skipped)
	}
	if len(got.Backups) != KeepBackups {
		t.Fatalf("%d", len(got.Backups))
	}
	var ids []string
	for _, x := range got.Backups {
		ids = append(ids, x.BackupID)
	}
	if !slices.IsSortedFunc(ids, func(a, b string) int { return strings.Compare(b, a) }) || ids[0] != idN(KeepBackups+1) || ids[KeepBackups-1] != idN(2) {
		t.Fatal(ids)
	}
	if got.Backups[0].Files[0].File != "codex/config.toml" || got.Backups[0].CreatedAt != "2026-10-24T12:00:11Z" {
		t.Fatalf("the first of two duplicate ids wins: %+v", got.Backups[0])
	}
}

func TestBackupIDsHaveOneFixedShape(t *testing.T) {
	if !ValidBackupID(id1) {
		t.Fatal(id1)
	}
	for _, bad := range []string{
		"",
		"../20261024T120000Z-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c4",
		"20261024T120000Z-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c/",
		"20261024T120000Z-0F8B2C1E-3A4D-4B5C-8D6E-7F8091A2B3C4",
		"20261024T120000Z-0f8b2c1e_3a4d-4b5c-8d6e-7f8091a2b3c4",
		"20261024X120000Z-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c4",
		"20261024T120000Z-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c4x",
		"20261024T120000Z-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c4a",
		"20261024T120000Z-01JABCDEF1234567890",
	} {
		if ValidBackupID(bad) {
			t.Fatalf("%q", bad)
		}
	}
	if _, ok := backupCreatedAt("20261399T120000Z-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c4"); ok {
		t.Fatal("an impossible date has no created_at")
	}
}

func TestRestorableTokensAreTheAllowlist(t *testing.T) {
	for _, ok := range []string{"codex/config.toml", "claude-default/settings.json", "claude-default/CLAUDE.md", "claude-cc12/RTK.md", "claude-cc1/statusline-command.sh"} {
		if !TokenOK(ok) {
			t.Fatal(ok)
		}
	}
	for _, bad := range []string{"", "codex/other.toml", "claude-cc/settings.json", "claude-ccx/settings.json", "claude-default/../settings.json", "claude-x/settings.json", "/etc/passwd", "claude-default/settings.json/x"} {
		if TokenOK(bad) {
			t.Fatal(bad)
		}
	}
}

func macVerifyBackupListScript(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../../../scripts/ops/host-baseline-sync-mac-verify.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	start := "<<'AM_LIST_SH'\n"
	from := strings.Index(text, start)
	if from < 0 {
		t.Fatal("no AM_LIST_SH heredoc")
	}
	from += len(start)
	n := strings.Index(text[from:], "\nAM_LIST_SH\n")
	if n < 0 {
		t.Fatal("AM_LIST_SH heredoc not closed")
	}
	return text[from : from+n+1]
}

func TestTheMacVerifyScriptEmbedsTheCurrentBackupListScript(t *testing.T) {
	if got, want := RenderBackupListSh(), macVerifyBackupListScript(t); got != want {
		t.Fatalf("backup list script differs from the Mac verifier (got %d bytes, want %d)", len(got), len(want))
	}
}
