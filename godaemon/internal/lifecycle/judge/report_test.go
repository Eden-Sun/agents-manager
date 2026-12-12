package judge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type reportDeps struct {
	fakeDeps
	notes []string
}

func (r *reportDeps) InsertSystemMessage(_ context.Context, _, note string) error {
	r.notes = append(r.notes, note)
	return nil
}

func reportRig(t *testing.T, claims, asks float64, fail bool) (*Service, *scriptedLLM, *reportDeps, ReportSample) {
	t.Helper()
	llm := &scriptedLLM{reply: func(map[string]any) ([]byte, error) {
		if fail {
			return nil, errors.New("http 500")
		}
		return json.Marshal(map[string]any{
			"model": "jev-1.14.0",
			"answers": map[string]any{
				"claims_verified":    map[string]any{"type": "noul", "noul": claims},
				"asks_parent_action": map[string]any{"type": "noul", "noul": asks},
			},
			"usage": map[string]any{"input_tokens": 1400},
		})
	}}
	svc, store, _ := newRig(t, llm)
	seedProject(t, store, "P1", "agents-manager")
	seedBot(t, store, "bot-parent", "P1", "parent", "claude", "", "")
	seedBot(t, store, "bot-child", "P1", "child", "claude", "bot-parent", "")
	mustExec(t, store, "INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,?)", "conv-bot-parent", "bot-parent", seedTS)
	seedAssignment(t, store, "A1", "bot-child", "把功能做完", "awaiting_review", 1)
	return svc, llm, &reportDeps{fakeDeps: fakeDeps{keyReady: true}}, ReportSample{AssignmentID: "A1", BotID: "bot-child"}
}

type reportLedger struct {
	claims, asks *float64
	err          *string
	verdict      string
}

func ledgerOf(t *testing.T, store *db.CoreStore, assignment string) reportLedger {
	t.Helper()
	var out reportLedger
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(),
			"SELECT claims_verified, asks_parent_action, error, regex_verdict FROM judge_shadow WHERE assignment_id = ?", assignment)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(&out.claims, &out.asks, &out.err, &out.verdict)
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAReportThatClaimsAPassingCheckIsRecordedAndNotFlagged(t *testing.T) {
	svc, llm, deps, smp := reportRig(t, 0.96, 0.21, false)
	smp.Report = "cargo test 12 passed. commit abcdef1."
	flag, err := svc.ObserveReport(context.Background(), cfgFor(true, "P1"), deps, smp)
	if err != nil || flag == nil || flag.MissingVerification || flag.NeedsParent {
		t.Fatalf("flag = %+v, %v; want no flag", flag, err)
	}
	if kinds := inboxKinds(t, svc.store); len(kinds) != 0 {
		t.Fatalf("inbox = %v, want empty", kinds)
	}
	if len(deps.notes) != 0 {
		t.Fatalf("parent notes = %v, want none", deps.notes)
	}
	l := ledgerOf(t, svc.store, "A1")
	if l.claims == nil || *l.claims != 0.96 || l.asks == nil || *l.asks != 0.21 || l.err != nil || l.verdict != ReportVerdict {
		t.Fatalf("ledger = %+v", l)
	}
	if st := assignmentStatus(t, svc.store, "A1"); st != "awaiting_review" {
		t.Fatalf("status = %s, want unchanged", st)
	}
	if llm.count() != 1 {
		t.Fatalf("jev calls = %d, want 1", llm.count())
	}
}

func TestAReportWithoutAVerificationClaimFlagsTheParentAndDoesNotBlock(t *testing.T) {
	svc, llm, deps, smp := reportRig(t, 0.08, 0.30, false)
	smp.Report = "做完了，還沒跑測試。token ghp_abcdefghijklmnopqrstuvwxyz0123456789 不要送出去。"
	flag, err := svc.ObserveReport(context.Background(), cfgFor(true, "P1"), deps, smp)
	if err != nil || flag == nil || !flag.MissingVerification || flag.NeedsParent {
		t.Fatalf("flag = %+v, %v; want missing_verification only", flag, err)
	}
	if st := assignmentStatus(t, svc.store, "A1"); st != "awaiting_review" {
		t.Fatalf("status = %s, want unchanged", st)
	}
	inbox := inboxPayloads(t, svc.store, "judge_report_evidence")
	if len(inbox) != 1 {
		t.Fatalf("inbox = %d, want 1", len(inbox))
	}
	raw, _ := json.Marshal(inbox[0])
	if !strings.Contains(string(raw), "missing_verification") || !strings.Contains(string(raw), "不阻擋") {
		t.Fatalf("payload = %s", raw)
	}
	if strings.Contains(string(raw), "ghp_") {
		t.Fatalf("flag carries the raw report: %s", raw)
	}
	if inbox[0]["suggested_by"] != "jev" || inbox[0]["suggestion_only"] != true {
		t.Fatalf("payload marks = %v", inbox[0])
	}
	if !strings.Contains(inbox[0]["action"].(string), "8%") {
		t.Fatalf("action = %v", inbox[0]["action"])
	}
	if len(deps.notes) != 1 || !strings.Contains(deps.notes[0], "A1") || strings.Contains(deps.notes[0], "ghp_") {
		t.Fatalf("parent notes = %v", deps.notes)
	}
	if sent := string(mustJSON(t, llm.bodies[0])); strings.Contains(sent, "ghp_") || !strings.Contains(sent, "asks_parent_action") {
		t.Fatalf("request = %s", sent)
	}
	again, err := svc.ObserveReport(context.Background(), cfgFor(true, "P1"), deps, smp)
	if err != nil || again != nil || llm.count() != 1 {
		t.Fatalf("second observe = %+v, %v, calls %d; want skipped", again, err, llm.count())
	}
}

func TestAVerifiedReportThatAsksTheParentToActIsFlaggedToo(t *testing.T) {
	svc, _, deps, smp := reportRig(t, 0.97, 0.91, false)
	smp.Report = "tests passed. please restart the daemon."
	flag, err := svc.ObserveReport(context.Background(), cfgFor(true, "P1"), deps, smp)
	if err != nil || flag == nil || flag.MissingVerification || !flag.NeedsParent {
		t.Fatalf("flag = %+v, %v; want needs_parent only", flag, err)
	}
	inbox := inboxPayloads(t, svc.store, "judge_report_evidence")
	if len(inbox) != 1 {
		t.Fatalf("inbox = %d", len(inbox))
	}
	raw, _ := json.Marshal(inbox[0])
	if !strings.Contains(string(raw), "needs_parent_action") || strings.Contains(string(raw), "missing_verification") {
		t.Fatalf("payload = %s", raw)
	}
	if st := assignmentStatus(t, svc.store, "A1"); st != "awaiting_review" {
		t.Fatalf("status = %s", st)
	}
}

func TestAFailingJevWritesTheLedgerAndRaisesNothing(t *testing.T) {
	svc, llm, deps, smp := reportRig(t, 0, 0, true)
	smp.Report = "做完了。"
	flag, err := svc.ObserveReport(context.Background(), cfgFor(true, "P1"), deps, smp)
	if err != nil || flag != nil {
		t.Fatalf("flag = %+v, %v; want nil", flag, err)
	}
	if n := len(inboxPayloads(t, svc.store, "judge_report_evidence")); n != 0 {
		t.Fatalf("inbox = %d, want 0", n)
	}
	if len(deps.notes) != 0 {
		t.Fatalf("parent notes = %v", deps.notes)
	}
	l := ledgerOf(t, svc.store, "A1")
	if l.claims != nil || l.asks != nil || l.err == nil || *l.err != "http 500" {
		t.Fatalf("ledger = %+v", l)
	}
	if llm.count() != 1 {
		t.Fatalf("jev calls = %d, want 1 (no retry)", llm.count())
	}
}

func TestADisabledJudgeNeverCallsForAReport(t *testing.T) {
	svc, llm, deps, smp := reportRig(t, 0.1, 0.1, false)
	smp.Report = "還沒跑測試"
	_, err := svc.ObserveReport(context.Background(), cfgFor(false, "P1"), deps, smp)
	var skip *SkipError
	if !errors.As(err, &skip) || skip.Skip != SkipDisabled {
		t.Fatalf("err = %v, want SkipDisabled", err)
	}
	if llm.count() != 0 {
		t.Fatalf("jev calls = %d, want 0", llm.count())
	}
}

func TestTheFlagThresholdAndTheTwoMeasuredQuestions(t *testing.T) {
	if f := DecideReport(0.80, 0.79); f.Raise() {
		t.Fatalf("0.8 claim and 0.79 ask = %+v, want no flag", f)
	}
	if f := DecideReport(0.79, 0.10); !f.MissingVerification || f.NeedsParent {
		t.Fatalf("0.79 claim = %+v", f)
	}
	if f := DecideReport(0.95, 0.80); f.MissingVerification || !f.NeedsParent {
		t.Fatalf("0.80 ask = %+v", f)
	}
	both := DecideReport(0.11, 0.91)
	if got := both.Reasons(); len(got) != 2 || got[0] != "missing_verification" || got[1] != "needs_parent_action" {
		t.Fatalf("reasons = %v", got)
	}
	body := ReportRequestBody("jev-1.14.0", "cargo test 通過。commit abcdef1。")
	state := body["state"].(map[string]any)
	if len(state) != 1 || state["report"] == nil {
		t.Fatalf("state = %v", state)
	}
	qs := body["questions"].(map[string]any)
	if len(qs) != 2 || qs["claims_verified"] == nil || qs["asks_parent_action"] == nil {
		t.Fatalf("questions = %v", qs)
	}
	if strings.Contains(string(mustJSON(t, body)), "assignment") {
		t.Fatal("request carries assignment identity")
	}
}

func TestNoteClearedDoesNotStampAReportRow(t *testing.T) {
	svc, _, deps, smp := reportRig(t, 0.96, 0.1, false)
	smp.Report = "tests passed, 4 ok."
	if _, err := svc.ObserveReport(context.Background(), cfgFor(true, "P1"), deps, smp); err != nil {
		t.Fatal(err)
	}
	if err := svc.NoteCleared(context.Background(), "bot-child"); err != nil {
		t.Fatal(err)
	}
	var cleared *string
	if err := svc.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT cleared_at FROM judge_shadow WHERE assignment_id = 'A1'")
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&cleared)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if cleared != nil {
		t.Fatalf("cleared_at = %s, want nil for report_evidence", *cleared)
	}
}
