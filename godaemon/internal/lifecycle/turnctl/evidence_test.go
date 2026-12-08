package turnctl

import (
	"context"
	"database/sql"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/fence"
)

func p(s string) *string { return &s }

func admitted(t *testing.T, run string) fence.Admitted {
	t.Helper()
	a, ok := fence.Ownership{Kind: fence.Current}.Admit(run)
	if !ok {
		t.Fatal("not admitted")
	}
	return a
}

func row(t *testing.T, rw *sql.DB, id string) string {
	t.Helper()
	var out string
	err := rw.QueryRow("SELECT status||'/'||delivery||'/'||COALESCE(run_id,'-')||'/'||COALESCE(native_session_id,'-')||'/'||COALESCE(native_turn_id,'-')||'/'||delivery_verified||'/'||flush_retries||'/'||(completed_at IS NOT NULL)||'/'||(next_flush_at IS NOT NULL) FROM turns WHERE id=?", id).Scan(&out)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func turn(t *testing.T, rw *sql.DB, id, run, status, delivery string) {
	t.Helper()
	var r any
	if run != "" {
		r = run
	}
	if _, err := rw.Exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivery_verified, created_at) VALUES (?,'c',?,'web',?,?,0,'t')", id, r, status, delivery); err != nil {
		t.Fatal(err)
	}
}

func want(t *testing.T, got Outcome, err error, kind Kind, now string) {
	t.Helper()
	if err != nil || got.Kind != kind || got.Now != now {
		t.Fatalf("got %+v err %v, want %v %q", got, err, kind, now)
	}
}

func is(t *testing.T, rw *sql.DB, id, state string) {
	t.Helper()
	if got := row(t, rw, id); got != state {
		t.Fatalf("%s = %s, want %s", id, got, state)
	}
}

func TestHookShapesCloseOnceAndOnlyOnTheAdmittedGeneration(t *testing.T) {
	ctx := context.Background()
	rw := open(t)
	ev := func(s, turnID string) NativeEvidence { return NativeEvidence{SessionID: p(s), TurnID: p(turnID)} }
	mine := admitted(t, "r")

	turn(t, rw, "t", "r", "in_flight", "unknown")
	out, err := CompleteWithNativeEvidence(ctx, rw, "t", mine, ev("s1", "p1"))
	want(t, out, err, Applied, "")
	is(t, rw, "t", "completed/ok/r/s1/p1/1/0/1/0")
	var first, again string
	rw.QueryRow("SELECT completed_at FROM turns WHERE id='t'").Scan(&first)
	out, err = CompleteWithNativeEvidence(ctx, rw, "t", mine, ev("s1", "p2"))
	want(t, out, err, Raced, "completed")
	out, err = FailWithNativeEvidence(ctx, rw, "t", mine, ev("s1", "p3"))
	want(t, out, err, Raced, "completed")
	rw.QueryRow("SELECT completed_at FROM turns WHERE id='t'").Scan(&again)
	is(t, rw, "t", "completed/ok/r/s1/p1/1/0/1/0")
	if first == "" || first != again {
		t.Fatalf("completed_at moved: %q -> %q", first, again)
	}

	exec(t, rw, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('other','b','exited','unknown','t')")
	turn(t, rw, "stale", "other", "in_flight", "ok")
	for _, a := range []fence.Admitted{mine, {}} {
		out, err = CompleteWithNativeEvidence(ctx, rw, "stale", a, ev("s9", "p9"))
		want(t, out, err, Fenced, "")
		out, err = FailWithNativeEvidence(ctx, rw, "stale", a, ev("s9", "p9"))
		want(t, out, err, Fenced, "")
	}
	is(t, rw, "stale", "in_flight/ok/other/-/-/0/0/0/0")
	exec(t, rw, "UPDATE turns SET status='failed' WHERE id='stale'")

	turn(t, rw, "f", "r", "in_flight", "ok")
	out, err = FailWithNativeEvidence(ctx, rw, "f", mine, ev("s1", "p4"))
	want(t, out, err, Applied, "")
	is(t, rw, "f", "failed/ok/r/s1/p4/0/0/1/0")
	out, err = CompleteWithNativeEvidence(ctx, rw, "nope", mine, NativeEvidence{})
	want(t, out, err, Missing, "")
}

func TestConcurrentHookCloseHasExactlyOneWinner(t *testing.T) {
	ctx := context.Background()
	rw := open(t)
	rw.SetMaxOpenConns(1)
	turn(t, rw, "t", "r", "in_flight", "ok")
	mine := admitted(t, "r")
	var wg sync.WaitGroup
	got := make([]Kind, 8)
	for i := range got {
		wg.Go(func() {
			closer := CompleteWithNativeEvidence
			if i%2 == 1 {
				closer = FailWithNativeEvidence
			}
			out, err := closer(ctx, rw, "t", mine, NativeEvidence{})
			if err != nil {
				t.Error(err)
			}
			got[i] = out.Kind
		})
	}
	wg.Wait()
	slices.Sort(got)
	if !slices.Equal(got, []Kind{Applied, Raced, Raced, Raced, Raced, Raced, Raced, Raced}) {
		t.Fatal(got)
	}
}

func TestQueueShapesHaveExactlyOneWinnerPerRace(t *testing.T) {
	ctx := context.Background()
	rw := open(t)
	const later = "2099-01-01T00:00:00.000Z"
	exec(t, rw, "UPDATE turns SET delivery_verified=0")
	out, err := ClaimQueued(ctx, rw, "q", "r")
	want(t, out, err, Applied, "")
	out, err = RetractQueued(ctx, rw, "q")
	want(t, out, err, Raced, "in_flight")
	is(t, rw, "q", "in_flight/pending/r/-/-/0/0/0/0")
	out, err = ReturnToQueue(ctx, rw, "q", later)
	want(t, out, err, Applied, "")
	is(t, rw, "q", "queued/pending/-/-/-/0/1/0/1")
	out, err = ReturnToQueue(ctx, rw, "q", later)
	want(t, out, err, Raced, "queued")
	is(t, rw, "q", "queued/pending/-/-/-/0/1/0/1")
	out, err = RetractQueued(ctx, rw, "q")
	want(t, out, err, Applied, "")
	is(t, rw, "q", "failed/failed/-/-/-/0/1/1/0")
	out, err = ClaimQueued(ctx, rw, "q", "r")
	want(t, out, err, Raced, "failed")
	out, err = RetractQueued(ctx, rw, "q")
	want(t, out, err, Raced, "failed")
	turn(t, rw, "q2", "", "queued", "pending")
	exec(t, rw, "UPDATE runs SET state='exited'")
	out, err = ClaimQueued(ctx, rw, "q2", "r")
	want(t, out, err, Fenced, "")
	is(t, rw, "q2", "queued/pending/-/-/-/0/0/0/0")
}

func TestSetStatusReportsWhyATransitionDidNotHappen(t *testing.T) {
	ctx := context.Background()
	rw := open(t)
	turn(t, rw, "s1", "", "in_flight", "ok")
	out, err := SetStatusOn(ctx, rw, "s1", "in_flight", "failed", "測試")
	want(t, out, err, Applied, "")
	is(t, rw, "s1", "failed/ok/-/-/-/0/0/1/0")
	out, err = SetStatusOn(ctx, rw, "s1", "in_flight", "failed", "測試")
	want(t, out, err, Raced, "failed")
	out, err = SetStatusOn(ctx, rw, "nope", "in_flight", "failed", "測試")
	want(t, out, err, Missing, "")
	out, err = SetStatusOn(ctx, rw, "s1", "failed", "in_flight", "測試")
	if err == nil || !strings.Contains(err.Error(), "illegal turn status transition") || out.Kind != NotRun {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestTheGuardRefusesToResurrectAFinishedTurn(t *testing.T) {
	rw := open(t)
	exec(t, rw, "DELETE FROM turns")
	turn(t, rw, "t1", "", "in_flight", "ok")
	for _, to := range []string{"queued", "in_flight", "completed"} {
		exec(t, rw, "UPDATE turns SET status='"+to+"' WHERE id='t1'")
	}
	for _, bad := range []string{"in_flight", "queued"} {
		if _, err := rw.Exec("UPDATE turns SET status=? WHERE id='t1'", bad); err == nil || !strings.Contains(err.Error(), "illegal turn status transition") {
			t.Fatalf("completed -> %s: %v", bad, err)
		}
	}
	exec(t, rw, "UPDATE turns SET status='completed' WHERE id='t1'")
	is(t, rw, "t1", "completed/ok/-/-/-/0/0/0/0")
}

func TestTheTransitionTableIsSelfConsistent(t *testing.T) {
	statuses := []string{"queued", "in_flight", "completed", "completed_fallback", "failed"}
	outgoing := map[string][]string{}
	for _, e := range db.TurnLegalEdges {
		if !slices.Contains(statuses, e.From) || !slices.Contains(statuses, e.To) {
			t.Fatal("unknown status", e)
		}
		if slices.Contains(db.TurnActiveStatuses, e.To) && db.IsTerminalTurnStatus(e.From) {
			t.Fatal("terminal back to active", e)
		}
		outgoing[e.From] = append(outgoing[e.From], e.To)
	}
	for _, s := range statuses {
		if !db.IsTerminalTurnStatus(s) {
			continue
		}
		if !db.IsLegalTurnTransition(s, s) {
			t.Fatal("idempotent rewrite", s)
		}
		for _, active := range db.TurnActiveStatuses {
			if db.IsLegalTurnTransition(s, active) {
				t.Fatal(s, active)
			}
		}
	}
	if len(outgoing["completed"])+len(outgoing["failed"]) != 0 || !slices.Equal(outgoing["completed_fallback"], []string{"completed"}) {
		t.Fatal(outgoing)
	}
	if db.IsLegalTurnTransition("completed", "completed_fallback") || !db.IsLegalTurnTransition("in_flight", "queued") || db.IsLegalTurnTransition("queued", "completed") {
		t.Fatal("edges")
	}
}

const apiSeed = `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('a','p','a','claude-api','h2','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('ca','a','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('ra','a','running','working','t');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivery_verified, created_at) VALUES ('ta','ca','ra','web','in_flight','ok',0,'t');
`

func TestAPIBotShapesNeedTheExactLiveOwner(t *testing.T) {
	ctx := context.Background()
	rw := open(t)
	exec(t, rw, apiSeed)
	fenced := func(bot, run string) {
		t.Helper()
		out, err := CompleteAPIBotOn(ctx, rw, bot, run, "ta")
		want(t, out, err, Fenced, "")
		out, err = FailAPIBotOn(ctx, rw, bot, run, "ta")
		want(t, out, err, Fenced, "")
		is(t, rw, "ta", "in_flight/ok/ra/-/-/0/0/0/0")
	}
	fenced("b", "ra")
	fenced("a", "r")
	exec(t, rw, "UPDATE runs SET state='stopping' WHERE id='ra'")
	fenced("a", "ra")
	exec(t, rw, "UPDATE runs SET state='running' WHERE id='ra'")
	exec(t, rw, "UPDATE bots SET deleted_at='t' WHERE id='a'")
	fenced("a", "ra")
	exec(t, rw, "UPDATE bots SET deleted_at=NULL, kind='claude' WHERE id='a'")
	fenced("a", "ra")
	exec(t, rw, "UPDATE bots SET kind='claude-api' WHERE id='a'")
	out, err := CompleteAPIBotOn(ctx, rw, "a", "ra", "ta")
	want(t, out, err, Applied, "")
	is(t, rw, "ta", "completed/ok/ra/-/-/0/0/1/0")
	out, err = FailAPIBotOn(ctx, rw, "a", "ra", "ta")
	want(t, out, err, Raced, "completed")
}

func TestAbandoningAnAPIRunFailsOnlyItsLiveTurns(t *testing.T) {
	ctx := context.Background()
	rw := open(t)
	exec(t, rw, apiSeed)
	turn(t, rw, "other", "r", "in_flight", "ok")
	exec(t, rw, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivery_verified, created_at) VALUES ('qa','ca','ra','web','queued','pending',0,'t')")
	for _, wrong := range [][2]string{{"b", "r"}, {"a", "r"}} {
		if n, err := AbandonAPIRunTurnsOn(ctx, rw, wrong[0], wrong[1]); err != nil || n != 0 {
			t.Fatal(wrong, n, err)
		}
	}
	if n, err := AbandonAPIRunTurnsOn(ctx, rw, "a", "ra"); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	is(t, rw, "ta", "failed/ok/ra/-/-/0/0/1/0")
	is(t, rw, "qa", "failed/failed/ra/-/-/0/0/1/0")
	is(t, rw, "other", "in_flight/ok/r/-/-/0/0/0/0")
}

func TestTurnControllerSQLMatchesRust(t *testing.T) {
	raw, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/turn_controller.rs")
	if err != nil {
		t.Fatal(err)
	}
	fold := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	src := fold(string(raw))
	statements := []string{completeWithEvidenceSQL, failWithEvidenceSQL, `"` + fencedRun + `"`}
	for _, s := range []string{apiTerminalSQL, apiAbandonSQL} {
		statements = append(statements, strings.Split(s, kinds.APISQLList)...)
	}
	for _, s := range statements {
		if !strings.Contains(src, fold(s)) {
			t.Errorf("turn_controller.rs 沒有：%s", s)
		}
	}
}
