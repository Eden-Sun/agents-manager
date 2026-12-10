package reconcile

import (
	"strings"
	"testing"
)

func TestReconcileSQLMatchesTheRustSourcesVerbatim(t *testing.T) {
	src := readRustSource(t, "../../../../daemon/src/reconcile.rs")
	if !strings.Contains(src, `let expiry = db::ts_sql("expires_at");`) {
		t.Error("reconcile.rs no longer builds the credential expiry with ts_sql")
	}
	base := readRustSource(t, "../../../../crates/am-base/src/db.rs")
	star := func(s string) string {
		s = strings.Replace(s, "SELECT b.id FROM", "SELECT b.* FROM", 1)
		s = strings.Replace(s, "SELECT id FROM", "SELECT * FROM", 1)
		return s
	}
	for name, sql := range map[string]string{
		"sqlKeepRun":             sqlKeepRun,
		"sqlAdoptRun":            sqlAdoptRun,
		"sqlBindProjectWS":       sqlBindProjectWS,
		"sqlEndedRunCount":       sqlEndedRunCount,
		"sqlAdoptOrphanDelivery": sqlAdoptOrphanDelivery,
		"sqlPaneOccupied":        sqlPaneOccupied,
		"sqlDeadPanes":           sqlDeadPanes,
		"sqlCodexNoRuntime":      sqlCodexNoRuntime,
		"sqlRefreshChildKind":    sqlRefreshChildKind,
		"sqlResetRunRuntime":     sqlResetRunRuntime,
		"sqlParentOwner":         sqlParentOwner,
		"sqlNativeChildIDs":      sqlNativeChildIDs,
		"sqlReuseChild":          sqlReuseChild,
		"sqlNameTaken":           sqlNameTaken,
		"sqlInsertChild":         sqlInsertChild,
		"sqlChildRun":            sqlChildRun,
		"sqlPendingCreds":        strings.Replace(sqlPendingCreds, sqlExpiry, "{expiry}", 1),
		"sqlActivateCred":        strings.Replace(sqlActivateCred, sqlExpiry, "{expiry}", 1),
		"sqlRevokeCred":          sqlRevokeCred,
		"sqlProjectManager":      sqlProjectManager,
		"sqlAgyRuntimeModel":     sqlAgyRuntimeModel,
		"sqlChildModel":          sqlChildModel,
		"sqlClearProjectWS":      sqlClearProjectWS,
		"sqlNewestRunID":         star(sqlNewestRunID),
		"sqlNewestTerminalRun":   star(sqlNewestTerminalRun),
		"sqlChildLatestRun":      star(sqlChildLatestRun),
		"sqlLiveParentOnHost":    star(sqlLiveParentOnHost),
	} {
		if !strings.Contains(src, collapseSpace(sql)) && !strings.Contains(src, strings.ReplaceAll(collapseSpace(sql), " ", "")) {
			t.Errorf("reconcile.rs drifted: %s", name)
		}
	}
	for name, sql := range map[string]string{
		"sqlLiveProjectIDs":   star(sqlLiveProjectIDs),
		"sqlLiveBotIDsOnHost": star(sqlLiveBotIDsOnHost),
		"sqlClearSleep":       sqlClearSleep,
		"sqlExpiry":           strings.ReplaceAll(sqlExpiry, "expires_at", "{col}"),
	} {
		if !strings.Contains(base, collapseSpace(sql)) {
			t.Errorf("am-base db.rs drifted: %s", name)
		}
	}
}
