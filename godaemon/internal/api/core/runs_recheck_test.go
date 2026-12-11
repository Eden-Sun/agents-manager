package core

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestRecheckStatusAnswersTheRunnersReportLikeRust(t *testing.T) {
	e := newEnv(t)
	turn, secs, restart := "t1", int64(42), "restart"
	e.f.recheck = RecheckResult{RunID: "r1", Outcome: "background", Reason: "background_work", TurnID: &turn,
		Changed: RecheckChanges{Turn: true}, Before: RecheckStatus{"running", "working"}, After: RecheckStatus{"running", "idle"},
		BackgroundJobs: 2, BackgroundSecs: &secs, ScreenSummary: &[]string{"a"}, Suggest: &restart}
	want(t, e.do(http.MethodPost, "/api/bots/b/recheck-status", "", asUser), http.StatusOK,
		`{"run_id":"r1","outcome":"background","reason":"background_work","turn_id":"t1","changed":{"status":false,"turn":true,"composer_warning":false},"before":{"state":"running","agent_status":"working"},"after":{"state":"running","agent_status":"idle"},"queued_scheduled":false,"background_jobs":2,"background_secs":42,"background_stuck":false,"screen_summary":["a"],"suggest":"restart"}`)
	e.f.recheck = RecheckResult{RunID: "r1", Outcome: "idle", Reason: "empty_composer"}
	want(t, e.do(http.MethodPost, "/api/bots/b/recheck-status", "", asUser), http.StatusOK,
		`{"run_id":"r1","outcome":"idle","reason":"empty_composer","turn_id":null,"changed":{"status":false,"turn":false,"composer_warning":false},"before":{"state":"","agent_status":""},"after":{"state":"","agent_status":""},"queued_scheduled":false,"background_jobs":0,"background_secs":null,"background_stuck":false}`)
	for _, rows := range []*[]string{{}, new([]string)} {
		e.f.recheck = RecheckResult{RunID: "r1", Outcome: "unreadable", Reason: "missing_composer", ScreenSummary: rows}
		want(t, e.do(http.MethodPost, "/api/bots/b/recheck-status", "", asUser), http.StatusOK,
			`{"run_id":"r1","outcome":"unreadable","reason":"missing_composer","turn_id":null,"changed":{"status":false,"turn":false,"composer_warning":false},"before":{"state":"","agent_status":""},"after":{"state":"","agent_status":""},"queued_scheduled":false,"background_jobs":0,"background_secs":null,"background_stuck":false,"screen_summary":[]}`)
	}
	e.calls(t, "recheck:b:true,recheck:b:true,recheck:b:true,recheck:b:true")
}

func TestRecheckStatusIsForTheUserAndAGMOnly(t *testing.T) {
	e := newEnv(t)
	if w := e.do(http.MethodPost, "/api/bots/b/recheck-status", "", asPlain); w.Code != http.StatusForbidden {
		t.Fatalf("plain: %d %s", w.Code, w.Body)
	}
	if w := e.do(http.MethodPost, "/api/bots/agm/recheck-status", "", asAGM); w.Code != http.StatusOK {
		t.Fatalf("agm: %d %s", w.Code, w.Body)
	}
	e.calls(t, "recheck:agm:true")
}

func TestRecheckStatusErrorsKeepTheirRustShape(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct {
		err  error
		code int
		body string
	}{
		{&ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{"error": "recheck_requires_terminal"}}, http.StatusUnprocessableEntity, `{"error":"recheck_requires_terminal"}`},
		{&ports.LcError{Kind: ports.LcNotFound, Message: "bot"}, http.StatusNotFound, `{"error":"not_found","what":"bot"}`},
	} {
		e.f.err = c.err
		want(t, e.do(http.MethodPost, "/api/bots/b/recheck-status", "", asUser), c.code, c.body)
	}
}

func TestRecheckWireFieldsAreRusts(t *testing.T) {
	src, err := os.ReadFile("../../../../daemon/src/runners/recheck_status.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"run_id: String", "outcome: Outcome", "reason: &'static str", "turn_id: Option<String>", "changed: Changes", "before: Status", "after: Status",
		"queued_scheduled: bool", "background_jobs: u32", "background_secs: Option<i64>", "background_stuck: bool", "screen_summary: Option<Vec<String>>", "suggest: Option<&'static str>",
		"composer_warning: bool", "agent_status: String", `#[serde(skip_serializing_if = "Option::is_none")]`} {
		if !strings.Contains(string(src), f) {
			t.Fatalf("recheck_status.rs no longer has %q", f)
		}
	}
}
