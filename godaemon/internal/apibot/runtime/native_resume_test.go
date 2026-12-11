package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

func resumeRig(t *testing.T) *rig {
	t.Helper()
	g := newRig(t, nil)
	g.exec("UPDATE runs SET state='exited' WHERE id='r'")
	g.exec("UPDATE turns SET status='completed' WHERE id='t'")
	g.session("t", 1, settledCheckpoint)
	g.receipt("t", 1, "completed", "fixture", "applied")
	g.message("m", "t", "fixture")
	return g
}

func (g *rig) proveOn(newRun *string) (SessionCursor, error) {
	var cur SessionCursor
	var err error
	if werr := g.store.Write(context.Background(), func(q db.CoreConn) error {
		cur, err = ProveResumeOn(context.Background(), q, "b", "r", newRun)
		return nil
	}); werr != nil {
		g.t.Fatal(werr)
	}
	return cur, err
}

func (g *rig) mustRefuse(want ResumeProofKind, label string) ResumeProofError {
	g.t.Helper()
	_, err := g.proveOn(nil)
	var got ResumeProofError
	if !errors.As(err, &got) || got.Kind != want {
		g.t.Fatalf("%s: %+v", label, err)
	}
	return got
}

func TestResumeProofRequiresAppliedAndSettledCheckpointInBothModes(t *testing.T) {
	t.Parallel()
	g := resumeRig(t)
	cur, err := g.proveOn(nil)
	if err != nil || cur.Identity.SessionID != "s" || cur.Identity.RunID != "r" || cur.Identity.TurnID != "t" || cur.Revision != 1 {
		t.Fatalf("%+v %v", cur, err)
	}
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r2','b','running',?)", t0)
	prove := func() error {
		_, err := ProveNativeResume(context.Background(), g.store, "b", "r2", "r")
		return err
	}
	g.mustRefuse(ResumeReceiptUnsettled, "a start proof must not run beside a live run")
	g.exec("UPDATE runs SET state='exited' WHERE id='r2'")
	if err := prove(); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatalf("the rebind proof needs the new run to be running: %v", err)
	}
	g.exec("UPDATE runs SET state='running' WHERE id='r2'")
	if err := prove(); err != nil {
		t.Fatal(err)
	}
	g.exec("UPDATE runs SET state='exited' WHERE id='r2'")

	history := `{"messages":[],"responses":[{"id":"prior","model":"claude-opus-5-5","content":[],"stop_reason":"end_turn","usage":{}}],"api_pending":false,"tool_pending":null,"completed_tool_ids":[]}`
	g.exec("UPDATE api_bot_sessions SET checkpoint_json=?", history)
	g.exec("UPDATE bots SET model='claude-fable-5-2'")
	if _, err := g.proveOn(nil); err != nil {
		t.Fatalf("restart allows a transition between supported models: %v", err)
	}
	g.exec("UPDATE bots SET model='unsupported-model'")
	if got := g.mustRefuse(ResumeModelChanged, "unsupported model"); got.From != "claude-opus-5-5" || got.To != "unsupported-model" {
		t.Fatalf("%+v", got)
	}
	g.exec("UPDATE bots SET model=NULL")
	for name, checkpoint := range map[string]string{
		"api pending":  pendingAPICheckpt,
		"tool pending": `{"messages":[],"responses":[],"api_pending":false,"tool_pending":"fixture","completed_tool_ids":[]}`,
	} {
		g.exec("UPDATE api_bot_sessions SET checkpoint_json=?", checkpoint)
		g.mustRefuse(ResumeContextUnsettled, name)
	}
	g.exec("UPDATE api_bot_sessions SET checkpoint_json=?", settledCheckpoint)
	g.exec("UPDATE api_bot_join_receipts SET state='fenced'")
	g.mustRefuse(ResumeReceiptUnsettled, "fenced receipt")
}

func TestResumeProofNamesExpiredAndOversizedSessions(t *testing.T) {
	t.Parallel()
	g := resumeRig(t)
	g.exec("UPDATE api_bot_sessions SET expires_at='2020-01-01T00:00:00+00:00'")
	g.mustRefuse(ResumeSessionExpired, "expired")
	g.exec("UPDATE api_bot_sessions SET expires_at=?", db.IsoIn(3600))
	g.exec("UPDATE api_bot_sessions SET checkpoint_json=?", `"`+strings.Repeat("x", db.MaxCheckpointBytes)+`"`)
	g.mustRefuse(ResumeCheckpointTooLarge, "oversized")
	g.exec("DELETE FROM api_bot_join_receipts")
	g.exec("DELETE FROM api_bot_sessions")
	g.mustRefuse(ResumeUnconfirmed, "no session")
}

func TestResumeProofRefusesAnotherProvidersCheckpoint(t *testing.T) {
	t.Parallel()
	g := resumeRig(t)
	g.exec("UPDATE bots SET kind='openai-api'")
	g.mustRefuse(ResumeUnconfirmed, "anthropic checkpoint on an openai bot")
}
