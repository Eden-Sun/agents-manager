package composerdraft

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
)

func writeFile(path, body string) error { return os.WriteFile(path, []byte(body), 0o600) }

func userLine(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	return string(b)
}

func withLog(t *testing.T, f *fx) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := writeFile(path, ""); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE runs SET native_session_id='sess-d', transcript_path=? WHERE id='r'", path)
	f.reload()
	return path
}

func onEnterWrite(t *testing.T, f *fx, path string, lines ...string) {
	f.pane.onEnter = func() {
		var b strings.Builder
		for _, l := range lines {
			b.WriteString(l + "\n")
		}
		if err := writeFile(path, b.String()); err != nil {
			t.Error(err)
		}
	}
}

func (f *fx) submitAndConfirm(draft string) (delivery.Delivered, *string) {
	f.t.Helper()
	ctx := context.Background()
	proof, err := f.svc.DraftProof(ctx, f.pane, f.run, f.bot, "pane-d", draft)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.pane.SendKeys(ctx, "pane-d", delivery.SubmitEnter.Keys()); err != nil {
		f.t.Fatal(err)
	}
	d, exact, err := f.svc.Confirm(ctx, f.pane, f.run, f.bot, "pane-d", proof, 0, draft)
	if err != nil {
		f.t.Fatal(err)
	}
	return d, exact
}

func TestTheConversationKeepsTheSessionLogsTextNotTheScreenReading(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "尾巴有空白的假草稿")
	path := withLog(t, f)
	onEnterWrite(t, f, path, userLine("尾巴有空白的假草稿   "))
	d, exact := f.submitAndConfirm("尾巴有空白的假草稿")
	eq(t, d.Kind, delivery.Submitted, "submitted")
	eq(t, exact != nil && *exact == "尾巴有空白的假草稿   ", true, "exact text")
}

func TestTwoNewUserMessagesOneOfThemOursPicksOurs(t *testing.T) {
	t.Parallel()
	for _, ourFirst := range []bool{false, true} {
		draft := "兩則裡的本則草稿"
		f := newFx(t, "claude", draft)
		path := withLog(t, f)
		lines := []string{userLine("別人剛送的一句"), userLine(draft)}
		if ourFirst {
			lines = []string{userLine(draft), userLine("後面別人的一句")}
		}
		onEnterWrite(t, f, path, lines...)
		d, exact := f.submitAndConfirm(draft)
		eq(t, d.Kind, delivery.Submitted, "submitted")
		eq(t, exact != nil && *exact == draft, true, "ours")
		eq(t, len(f.pane.keys), 1, "只按一次送出鍵")
	}
}

func TestTwoNewUserMessagesNoneOursAcceptsTheScreenText(t *testing.T) {
	t.Parallel()
	draft := "畫面上讀到的草稿字"
	f := newFx(t, "claude", draft)
	path := withLog(t, f)
	onEnterWrite(t, f, path, userLine("別人一"), userLine("別人二"))
	d, exact := f.submitAndConfirm(draft)
	eq(t, d.Kind, delivery.Submitted, "submitted")
	eq(t, exact != nil && *exact == draft, true, "screen text")
}

func TestSubmittingWithoutASessionLogIsUnverified(t *testing.T) {
	t.Parallel()
	f := newFx(t, "grok", "一段留在框裡的假草稿")
	d, exact := f.submitAndConfirm("一段留在框裡的假草稿")
	eq(t, d.Kind, delivery.Unverified, "unverified")
	eq(t, exact == nil, true, "no exact text")
}

func TestADraftStillInTheBoxAfterEnterGetsExactlyOneMorePress(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "draft")
	path := withLog(t, f)
	ctx := context.Background()
	proof, err := f.svc.DraftProof(ctx, f.pane, f.run, f.bot, "pane-d", "draft")
	if err != nil {
		t.Fatal(err)
	}
	f.pane.keyErr = nil
	stuck := &stuckPane{fakePane: f.pane}
	d, _, err := f.svc.Confirm(ctx, stuck, f.run, f.bot, "pane-d", proof, 0, "draft")
	eq(t, err == nil && d.Kind == delivery.Unproven && d.Reason == "still_in_box", true, "unproven still in box")
	eq(t, stuck.enters, 1, "exactly one more Enter")
	_ = path
}

type stuckPane struct {
	*fakePane
	enters int
}

func (s *stuckPane) SendKeys(_ context.Context, _ string, keys []string) error {
	if keys[0] == "Enter" {
		s.enters++
	}
	return nil
}

func TestASessionChangeAfterEnterIsUnproven(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "draft")
	withLog(t, f)
	f.pane.onEnter = func() { f.exec("UPDATE runs SET native_session_id='other' WHERE id='r'") }
	d, _ := f.submitAndConfirm("draft")
	eq(t, d.Kind == delivery.Unproven && d.Reason == "session_changed", true, "session changed")
}

func (f *fx) seedTurn(draft string, proof *string) {
	f.t.Helper()
	f.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t')")
	f.exec(`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, created_at, prompt_text, auto_resend, composer_draft_proof)
		VALUES ('t1','c','r','web','in_flight','pending','crid','t',?,0,?)`, draft, proof)
	f.exec("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m1','c','t1','user',?,'web','t')", draft)
}

func (f *fx) turn() db.Turn {
	f.t.Helper()
	var turn *db.Turn
	if err := f.store.Read(func(q db.CoreConn) (err error) {
		turn, err = db.Fetch[db.Turn](context.Background(), q, "t1")
		return err
	}); err != nil || turn == nil {
		f.t.Fatalf("turn: %v", err)
	}
	return *turn
}

func (f *fx) message() string {
	f.t.Helper()
	var out string
	if err := f.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT content FROM messages WHERE id='m1'")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&out)
	}); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func TestAFailedExactTextCorrectionIsRetriedFromTheCheckpoint(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "screen text")
	path := withLog(t, f)
	cp := ProofCheckpoint(delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogClaude, Path: path, SessionID: "sess-d"}, 0)
	f.seedTurn("screen text", cp)
	if err := f.svc.RetryExactText(context.Background(), f.turn()); err == nil {
		t.Fatal("no new message in the log yet must stay pending")
	}
	eq(t, f.turn().ComposerDraftProof != nil, true, "the checkpoint survives a failed correction")
	exact := "transcript original text"
	if err := writeFile(path, userLine(exact)+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RetryExactText(context.Background(), f.turn()); err != nil {
		t.Fatal(err)
	}
	turn := f.turn()
	eq(t, f.message(), exact, "message corrected")
	eq(t, *turn.PromptText, exact, "prompt_text corrected")
	eq(t, turn.ComposerDraftProof == nil, true, "checkpoint cleared")
	if err := f.svc.RetryExactText(context.Background(), turn); err != nil {
		t.Fatal("no checkpoint is nothing to do")
	}
}

func TestAFailedExactTextWriteKeepsTheCheckpointAndTheOldText(t *testing.T) {
	t.Parallel()
	for name, trigger := range map[string]string{
		"message update fails": "BEFORE UPDATE OF content ON messages",
		"turn update fails":    "BEFORE UPDATE OF prompt_text ON turns",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFx(t, "claude", "screen text")
			path := withLog(t, f)
			cp := ProofCheckpoint(delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogClaude, Path: path, SessionID: "sess-d"}, 0)
			f.seedTurn("screen text", cp)
			exact := "transcript original text"
			if err := writeFile(path, userLine(exact)+"\n"); err != nil {
				t.Fatal(err)
			}
			f.rawExec("CREATE TRIGGER am_test_reject_correction " + trigger + " BEGIN SELECT RAISE(ABORT, 'injected correction failure'); END")
			if err := f.svc.RetryExactText(context.Background(), f.turn()); err == nil {
				t.Fatal("a failed correction write must be reported")
			}
			if err := f.svc.RecordExactText(context.Background(), "t1", "m1", exact); err == nil {
				t.Fatal("RecordExactText must return the write failure")
			}
			turn := f.turn()
			eq(t, f.message(), "screen text", "message rolled back")
			eq(t, *turn.PromptText, "screen text", "prompt_text untouched")
			eq(t, turn.ComposerDraftProof != nil, true, "the checkpoint survives a failed write")
			f.rawExec("DROP TRIGGER am_test_reject_correction")
			if err := f.svc.RetryExactText(context.Background(), f.turn()); err != nil {
				t.Fatal(err)
			}
			turn = f.turn()
			eq(t, f.message(), exact, "message corrected on retry")
			eq(t, *turn.PromptText, exact, "prompt_text corrected on retry")
			eq(t, turn.ComposerDraftProof == nil, true, "checkpoint cleared")
		})
	}
}

func TestRetryAfterAFailedCorrectionPicksOursOutOfTwoNewMessages(t *testing.T) {
	t.Parallel()
	draft := "重試時要挑出的本則"
	f := newFx(t, "claude", draft)
	path := withLog(t, f)
	cp := ProofCheckpoint(delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogClaude, Path: path, SessionID: "sess-d"}, 0)
	f.seedTurn(draft+" ", cp)
	if err := writeFile(path, userLine("別人剛送的")+"\n"+userLine(draft)+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RetryExactText(context.Background(), f.turn()); err != nil {
		t.Fatal(err)
	}
	eq(t, f.message(), draft, "ours picked")
	eq(t, f.turn().ComposerDraftProof == nil, true, "checkpoint cleared")
}

func TestRetryRefusesACheckpointThatNoLongerMatches(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "d")
	path := withLog(t, f)
	for name, c := range map[string]struct {
		proof delivery.Proof
		host  fakeHost
		log   string
	}{
		"session moved":  {delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogClaude, Path: path, SessionID: "other"}, fakeHost{local: true, allowed: true}, userLine("x")},
		"remote host":    {delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogClaude, Path: path, SessionID: "sess-d"}, fakeHost{allowed: true}, userLine("x")},
		"untrusted path": {delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogClaude, Path: path, SessionID: "sess-d"}, fakeHost{local: true}, userLine("x")},
		"wrong format":   {delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogCodex, Path: path, SessionID: "sess-d"}, fakeHost{local: true, allowed: true}, userLine("x")},
		"no new message": {delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogClaude, Path: path, SessionID: "sess-d"}, fakeHost{local: true, allowed: true}, ""},
		"blank message":  {delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogClaude, Path: path, SessionID: "sess-d"}, fakeHost{local: true, allowed: true}, userLine("   ")},
	} {
		g := newFx(t, "claude", "d")
		g.exec("UPDATE runs SET native_session_id='sess-d', transcript_path=? WHERE id='r'", path)
		g.svc.Host = c.host
		g.seedTurn("d", ProofCheckpoint(c.proof, 0))
		if err := writeFile(path, c.log+"\n"); err != nil {
			t.Fatal(err)
		}
		if err := g.svc.RetryExactText(context.Background(), g.turn()); err == nil {
			t.Fatalf("%s: must refuse", name)
		}
		eq(t, g.message(), "d", name+": untouched")
	}
	_ = f
}

func TestTheProofCheckpointIsTheRustJSONAndOnlyForATranscript(t *testing.T) {
	t.Parallel()
	cp := ProofCheckpoint(delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogCodex, Path: "/x/r.jsonl", SessionID: "s"}, 42)
	eq(t, cp != nil && *cp == `{"format":"codex","offset":42,"path":"/x/r.jsonl","session_id":"s"}`, true, "json")
	eq(t, ProofCheckpoint(delivery.Proof{Kind: delivery.ProofUnverified}, 0) == nil, true, "unverified has none")
}

func TestClearingTheProofCheckpointNeedsTheTurn(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "d")
	cp := "{}"
	f.seedTurn("d", &cp)
	if err := f.svc.ClearProofCheckpoint(context.Background(), "t1"); err != nil {
		t.Fatal(err)
	}
	eq(t, f.turn().ComposerDraftProof == nil, true, "cleared")
	if err := f.svc.ClearProofCheckpoint(context.Background(), "gone"); err == nil {
		t.Fatal("a missing turn is an error")
	}
	if err := f.svc.RecordExactText(context.Background(), "t1", "gone", "x"); err == nil {
		t.Fatal("a missing message is an error")
	}
	eq(t, f.message(), "d", "rolled back")
}

func TestOwnEntryMatchesIgnoringWhitespaceAndNeverMatchesABlankDraft(t *testing.T) {
	t.Parallel()
	got, ok := ownEntry([]string{"a b", "c\nd"}, "cd")
	eq(t, ok && got == "c\nd", true, "squashed match")
	_, ok = ownEntry([]string{" "}, "  ")
	eq(t, ok, false, "blank")
}
