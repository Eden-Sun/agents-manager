package reconcile

import (
	"os"
	"strings"
	"testing"
)

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func readRustSource(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return collapseSpace(string(b))
}

func TestBulkRestartSQLMatchesTheRustRunnerVerbatim(t *testing.T) {
	t.Parallel()
	src := readRustSource(t, "../../../../daemon/src/runners/bulk_restart.rs")
	for name, sql := range map[string]string{
		"sqlSupervisorBotID":   sqlSupervisorBotID,
		"sqlSupervisorDesired": sqlSupervisorDesired,
	} {
		if !strings.Contains(src, `"`+collapseSpace(sql)+`"`) {
			t.Errorf("%s is not verbatim in bulk_restart.rs: %s", name, sql)
		}
	}
	for _, s := range []string{
		`"restart for the claude update failed"`,
		`"bot_restart_failed:{batch_id}:{bot_id}"`,
		`"supervisor_restart_retry:{batch_id}"`,
		`"讀不到 bot 的類別，這次沒有動它（重啟要靠它決定走哪一條路）：{e:#}"`,
		`strip_prefix("background_jobs:")`,
		`notice.contains("需安裝")`,
		`const SUPERVISOR_WINDOW: Duration = Duration::from_secs(60);`,
		`const SUPERVISOR_POLL: Duration = Duration::from_secs(5);`,
	} {
		if !strings.Contains(src, s) {
			t.Errorf("bulk_restart.rs drifted: %s", s)
		}
	}
	if supervisorWindow.Seconds() != 60 || supervisorPoll.Seconds() != 5 {
		t.Error("supervisor verifier timing drifted")
	}
}

func TestSkipCodesAndLabelsMatchTheRustCoreVerbatim(t *testing.T) {
	t.Parallel()
	src := readRustSource(t, "../../../../crates/am-base/src/bulk_restart.rs")
	all := []Skip{SkipChild, SkipDefaultSession, SkipNotRunning, SkipWorking, SkipBlocked, SkipUnknownStatus, SkipTurnInFlight,
		SkipNeedsManualInstall, SkipNoLongerPending, SkipStateUnreadable, SkipHostSuperseded}
	for _, s := range all {
		if !strings.Contains(src, `=> "`+s.Code()+`"`) {
			t.Errorf("code %s is not in bulk_restart.rs", s.Code())
		}
		if !strings.Contains(src, `=> "`+s.Label()+`"`) {
			t.Errorf("label for %s is not in bulk_restart.rs: %s", s.Code(), s.Label())
		}
	}
	if !strings.Contains(src, `Skip::BackgroundJobs(_) => "background_jobs"`) || !strings.Contains(src, `format!("背景執行中（{n}）")`) {
		t.Error("background_jobs code/label drifted")
	}
	if !strings.Contains(src, `matches!(c.kind.as_str(), "claude" | "codex"`) || !strings.Contains(src, `) && c.has_update`) {
		t.Error("is_candidate drifted")
	}
}
