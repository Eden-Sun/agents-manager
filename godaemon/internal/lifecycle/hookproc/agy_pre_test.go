package hookproc

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lateproof"
)

const agyPreFixture = `{"artifactDirectoryPath":"/tmp/d/.gemini/antigravity-cli/brain/c-1","conversationId":"d721abb5-bb6b-48ad-a655-24bc51e375a4","initialNumSteps":1,"invocationNum":0,"lastUserInput":"test_last_user_input_ping","modelName":"gemini-3.8-flash-low","transcriptPath":"/tmp/d/.gemini/antigravity-cli/brain/c-1/.system_generated/logs/transcript_full.jsonl","workspacePaths":["/tmp/d"],"hookEventName":"PreInvocation"}`

const agyPrePrompt = "test_last_user_input_ping"

func agyPreBody(t *testing.T, edit func(map[string]any), received *string) hookrecv.HookBody {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal([]byte(agyPreFixture), &p); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(p)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	b := body(t, "g", "agy", string(raw))
	b.ReceivedAt = received
	return b
}

func (e env) agyPreTurn(id, run, origin, prompt, delivery string, verified int) {
	e.t.Helper()
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, prompt_text, delivery, delivery_verified, auto_resend, resend_count, delivered_at, created_at)
VALUES (?,'cg',?,?,'in_flight',?,?,?,0,0,?,?)`, id, run, origin, prompt, delivery, verified, e.ago(10*time.Second), e.ago(11*time.Second))
}

func (e env) turnsInRun(run string) string {
	return e.one("SELECT COUNT(*) FROM turns WHERE run_id=?", run)
}

func (e env) agyPreProcess(b hookrecv.HookBody) {
	e.t.Helper()
	if err := e.p.Process(ctx, b); err != nil {
		e.t.Fatal(err)
	}
}

func TestPreInvocationVerifiesDeliveryWhenStrictlyMatched(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
	e.agyPreProcess(agyPreBody(t, nil, strp(e.ago(9*time.Second))))
	if e.verified("t1") != "1" {
		t.Fatal("a strict match records delivery_verified", e.verified("t1"))
	}
	if got := e.one("SELECT auto_resend || ',' || resend_count FROM turns WHERE id='t1'"); got != "0,0" {
		t.Fatal("auto_resend and resend_count stay put", got)
	}
}

func TestPreInvocationSupportsCRLFLFAndTrimNormalization(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyPreTurn("t1", "rg", "web", "  hello\r\nworld  ", "ok", 0)
	e.agyPreProcess(agyPreBody(t, func(p map[string]any) { p["lastUserInput"] = "hello\nworld" }, strp(e.ago(8*time.Second))))
	if e.verified("t1") != "1" {
		t.Fatal("CRLF/LF and trim normalization still match", e.verified("t1"))
	}
}

func TestPreInvocationRejectsSubstringAndLooseMatch(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyPreTurn("t1", "rg", "web", agyPrePrompt+" and more text", "ok", 0)
	e.agyPreProcess(agyPreBody(t, nil, strp(e.ago(9*time.Second))))
	if e.verified("t1") != "0" {
		t.Fatal("a longer substring is not a match", e.verified("t1"))
	}
}

func TestPreInvocationGuardsTimeBounds(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
	e.agyPreProcess(agyPreBody(t, nil, strp(e.ago(11*time.Second))))
	if e.verified("t1") != "0" {
		t.Fatal("an event before delivered_at cannot verify", e.verified("t1"))
	}
	future := e.p.Clock.Now().Add(10 * time.Second).UTC().Format(millisLayout)
	e.agyPreProcess(agyPreBody(t, nil, &future))
	if e.verified("t1") != "0" {
		t.Fatal("an event more than 5s in the future cannot verify", e.verified("t1"))
	}
}

func TestPreInvocationIgnoresWhenMissingInputOrTruncated(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
	e.agyPreProcess(agyPreBody(t, func(p map[string]any) { delete(p, "lastUserInput") }, strp(e.ago(9*time.Second))))
	if e.verified("t1") != "0" {
		t.Fatal("a missing lastUserInput changes nothing", e.verified("t1"))
	}
	truncated := agyPreBody(t, nil, strp(e.ago(9*time.Second)))
	truncated.Truncated = true
	e.agyPreProcess(truncated)
	if e.verified("t1") != "0" {
		t.Fatal("a truncated body cannot verify", e.verified("t1"))
	}
}

func TestPreInvocationIgnoresExternalTurns(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyPreTurn("t1", "rg", "external", agyPrePrompt, "ok", 0)
	e.agyPreProcess(agyPreBody(t, nil, strp(e.ago(9*time.Second))))
	if e.verified("t1") != "0" {
		t.Fatal("an external turn is not confirmed by a delivery proof", e.verified("t1"))
	}
}

func TestLateProofPromoteAndHookOrderIsolation(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "unknown", 0)
	before := e.turnsInRun("rg")
	e.agyPreProcess(agyPreBody(t, nil, strp(e.ago(9*time.Second))))
	if got := e.one("SELECT delivery || ',' || delivery_verified || ',' || auto_resend FROM turns WHERE id='t1'"); got != "unknown,0,0" {
		t.Fatal("the helper only matches delivery='ok'; unknown is skipped", got)
	}
	svc := lateproof.New(lateproof.Deps{Store: e.p.DB, Clock: e.p.Clock})
	promoted, err := svc.Promote(ctx, "t1", delivery.Delivered{Kind: delivery.Unverified})
	if err != nil || !promoted {
		t.Fatal("unknown can be promoted", promoted, err)
	}
	e.agyPreProcess(agyPreBody(t, nil, strp(e.ago(9*time.Second))))
	if got := e.one("SELECT delivery || ',' || delivery_verified || ',' || auto_resend || ',' || resend_count FROM turns WHERE id='t1'"); got != "ok,1,0,1" {
		t.Fatal("after the promote the hook sets verified=1 and keeps resend_count", got)
	}
	if e.turnsInRun("rg") != before {
		t.Fatal("no extra turn is added")
	}

	e2 := setup(t)
	e2.agyPreTurn("t2", "rg", "web", agyPrePrompt, "ok", 0)
	e2.sql("UPDATE turns SET auto_resend = 1, resend_count = 1 WHERE id = 't2'")
	e2.agyPreProcess(agyPreBody(t, nil, strp(e2.ago(9*time.Second))))
	if got := e2.one("SELECT delivery_verified || ',' || auto_resend || ',' || resend_count FROM turns WHERE id='t2'"); got != "1,1,1" {
		t.Fatal("the hook verifies and does not touch the resend flags", got)
	}
	promoted, err = lateproof.New(lateproof.Deps{Store: e2.p.DB, Clock: e2.p.Clock}).Promote(ctx, "t2", delivery.Delivered{Kind: delivery.Unverified})
	if err != nil || promoted {
		t.Fatal("a turn that is not unknown cannot be promoted", promoted, err)
	}
	if got := e2.one("SELECT delivery || ',' || delivery_verified || ',' || auto_resend || ',' || resend_count FROM turns WHERE id='t2'"); got != "ok,1,1,1" {
		t.Fatal("a failed promote leaves the verified state and resend flags alone", got)
	}
}

func TestMultipleCandidatesRefuseVerification(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("DROP INDEX IF EXISTS turns_one_in_flight")
	e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
	e.agyPreTurn("t2", "rg", "web", agyPrePrompt, "ok", 0)
	e.agyPreProcess(agyPreBody(t, nil, strp(e.ago(9*time.Second))))
	if e.verified("t1") != "0" || e.verified("t2") != "0" {
		t.Fatal("with two same-text candidates the uniqueness guard refuses both", e.verified("t1"), e.verified("t2"))
	}
	if e.count("turn t1") != 0 || e.count("turn t2") != 0 {
		t.Fatal("a refused verification emits no turn update", e.log.all())
	}
	e.sql("UPDATE turns SET delivery_verified = 1 WHERE id = 't1'")
	e.agyPreProcess(agyPreBody(t, nil, strp(e.ago(9*time.Second))))
	if e.verified("t2") != "0" {
		t.Fatal("even with one already verified, two candidates still refuse the second", e.verified("t2"))
	}
}

func TestReplayHookEmitsTurnOnlyOnce(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
	b := agyPreBody(t, nil, strp(e.ago(9*time.Second)))
	e.agyPreProcess(b)
	if e.verified("t1") != "1" || e.count("turn t1") != 1 {
		t.Fatal("the first successful processing emits exactly one turn update", e.verified("t1"), e.log.all())
	}
	e.agyPreProcess(b)
	if e.verified("t1") != "1" {
		t.Fatal("the replay keeps verified=1", e.verified("t1"))
	}
	if e.count("turn t1") != 1 {
		t.Fatal("the replay emits no further turn update", e.log.all())
	}
}

func TestPreInvocationComprehensiveGuardsTable(t *testing.T) {
	t.Parallel()
	received := func(e env) *string { return strp(e.ago(9 * time.Second)) }

	t.Run("remote host", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
		e.sql("UPDATE projects SET host = 'remote-box' WHERE id = 'p'")
		e.agyPreProcess(agyPreBody(t, nil, received(e)))
		if e.verified("t1") != "0" {
			t.Fatal("a remote host does not verify", e.verified("t1"))
		}
	})
	t.Run("stale run", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
		e.sql("UPDATE runs SET state = 'exited' WHERE id = 'rg'")
		e.agyPreProcess(agyPreBody(t, nil, received(e)))
		if e.verified("t1") != "0" {
			t.Fatal("a stale run does not verify", e.verified("t1"))
		}
	})
	t.Run("a previous run's event", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
		b := agyPreBody(t, nil, received(e))
		other := "previous-run"
		b.RunID = &other
		e.agyPreProcess(b)
		if e.verified("t1") != "0" {
			t.Fatal("a previous run's event cannot verify the current turn", e.verified("t1"))
		}
	})
	t.Run("completed turn", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
		e.sql("UPDATE turns SET status = 'completed' WHERE id = 't1'")
		e.agyPreProcess(agyPreBody(t, nil, received(e)))
		if e.verified("t1") != "0" {
			t.Fatal("a completed turn is not verified", e.verified("t1"))
		}
	})
	t.Run("missing received_at", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
		e.agyPreProcess(agyPreBody(t, nil, nil))
		if e.verified("t1") != "0" {
			t.Fatal("a missing received_at does not verify", e.verified("t1"))
		}
	})
	t.Run("malformed received_at", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
		e.agyPreProcess(agyPreBody(t, nil, strp("not-a-datetime")))
		if e.verified("t1") != "0" {
			t.Fatal("a malformed received_at does not verify", e.verified("t1"))
		}
	})
	t.Run("null delivered_at", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
		e.sql("UPDATE turns SET delivered_at = NULL WHERE id = 't1'")
		e.agyPreProcess(agyPreBody(t, nil, received(e)))
		if e.verified("t1") != "0" {
			t.Fatal("a NULL delivered_at does not verify", e.verified("t1"))
		}
	})
	t.Run("numeric lastUserInput", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
		e.agyPreProcess(agyPreBody(t, func(p map[string]any) { p["lastUserInput"] = 123456 }, received(e)))
		if e.verified("t1") != "0" {
			t.Fatal("a numeric lastUserInput is ignored", e.verified("t1"))
		}
	})
	t.Run("blank lastUserInput", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.agyPreTurn("t1", "rg", "web", agyPrePrompt, "ok", 0)
		e.agyPreProcess(agyPreBody(t, func(p map[string]any) { p["lastUserInput"] = "   \n\t  " }, received(e)))
		if e.verified("t1") != "0" {
			t.Fatal("a blank lastUserInput is ignored", e.verified("t1"))
		}
	})
}
