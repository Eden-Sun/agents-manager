package reconcile

import (
	"strings"
	"testing"
)

func TestPaneHandlersMatchTheRustSourcesVerbatim(t *testing.T) {
	t.Parallel()
	src := readRustSource(t, "../../../../daemon/src/runners/panes.rs")
	for _, s := range []string{
		`"SELECT *` + sqlPaneWhere + `"`,
		`"` + sqlPaneDelete + `"`,
		`"` + sqlAliasDelete + `"`,
		`"` + sqlAliasUpsert + `"`,
		`"` + sqlAdoptPane + `"`,
		`if alias.chars().count() > 120 || alias.chars().any(char::is_control) {`,
		`"` + msgAliasInvalid + `"`,
		`"` + msgAgentPane + `"`,
		`LcError::conflict( "service pane needs confirm=true", json!({"reason": "service_pane", "pane": info, "unverified": live.is_none()}), )`,
		`Ok(Json(json!({"focused": true, "pane_id": pane_id})))`,
		`Ok(json!({"closed": true, "pane": info}))`,
	} {
		if !strings.Contains(src, collapseSpace(s)) {
			t.Errorf("runners/panes.rs drifted: %s", s)
		}
	}
	p11 := readRustSource(t, "../../../../daemon/src/runners/app_ports_p11.rs")
	for _, s := range []string{`"` + msgNotClosed + `"`, `format!("關閉後確認不了 pane 的狀態，紀錄保留：{e:#}")`} {
		if !strings.Contains(p11, s) {
			t.Errorf("app_ports_p11.rs drifted: %s", s)
		}
	}
	core := readRustSource(t, "../../../../daemon/src/panes.rs")
	for _, s := range []string{
		`if foreground.is_some() || !ports.is_empty() { "service" } else { "shell" }`,
		`let pid = i32::try_from(shell.shell_pid?).ok()?;`,
		`find(|p| p.pid != Some(i64::from(pid)))`,
	} {
		if !strings.Contains(core, collapseSpace(s)) {
			t.Errorf("panes.rs drifted: %s", s)
		}
	}
}
