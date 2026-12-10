package runner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

var codec = anthropic.Codec{}

func run(t *testing.T, ctx context.Context, m Model, tools Tools, j Journal, s *core.State, max int) (Halt, error) {
	t.Helper()
	return Run(ctx, codec, m, tools, j, s, max)
}

func errKind(err error) ErrorKind {
	var re *RunError
	if errors.As(err, &re) {
		return re.Kind
	}
	return 0
}

func TestPendingRecoveryAndCheckpointFailureNeverExecuteOrSend(t *testing.T) {
	t.Parallel()
	m := &scriptModel{}
	tools := &fakeTools{}
	s := initialState()
	id := "unknown"
	s.ToolPending = &id
	_, err := run(t, context.Background(), m, tools, &memJournal{}, &s, 2)
	if errKind(err) != ErrPendingUnknown {
		t.Fatalf("got %v", err)
	}
	s = initialState()
	_, err = run(t, context.Background(), m, tools, &memJournal{fail: true, failAt: 0}, &s, 2)
	var re *RunError
	if !errors.As(err, &re) || re.Kind != ErrJournal || re.Journal != FailDBWriteFailed {
		t.Fatalf("got %v", err)
	}
	if m.calls.Load() != 0 || len(tools.ids()) != 0 {
		t.Fatal("must not send or execute")
	}
}

func TestJournalFailureAfterToolIsUnknownAndNotReplayed(t *testing.T) {
	t.Parallel()
	m := &scriptModel{replies: []core.Response{resp([]any{toolUse("t1")}, "tool_use")}}
	tools := &fakeTools{}
	s := initialState()
	j := &memJournal{fail: true, failAt: 3}
	_, err := run(t, context.Background(), m, tools, j, &s, 2)
	if errKind(err) != ErrJournal {
		t.Fatalf("got %v", err)
	}
	if len(tools.ids()) != 1 {
		t.Fatal("tool must run once")
	}
	_, err = run(t, context.Background(), m, tools, j, &s, 2)
	if errKind(err) != ErrPendingUnknown {
		t.Fatalf("got %v", err)
	}
	if len(tools.ids()) != 1 {
		t.Fatal("tool must not replay")
	}
}

func TestRefusalTokenLimitUnknownReasonAndRoundBudgetAreDistinct(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reason string
		want   Halt
	}{
		{"refusal", Halt{Kind: HaltRefusal}},
		{"max_tokens", Halt{Kind: HaltMaxTokens}},
		{"pause_turn", Halt{Kind: HaltOther, Other: "pause_turn"}},
	} {
		m := &scriptModel{replies: []core.Response{resp(nil, tc.reason)}}
		s := initialState()
		halt, err := run(t, context.Background(), m, &fakeTools{}, &memJournal{}, &s, 1)
		if err != nil || halt != tc.want {
			t.Fatalf("%s: %v %v", tc.reason, halt, err)
		}
	}
	m := &scriptModel{replies: []core.Response{resp([]any{toolUse("t1")}, "tool_use")}}
	s := initialState()
	halt, err := run(t, context.Background(), m, &fakeTools{}, &memJournal{}, &s, 1)
	if err != nil || halt.Kind != HaltMaxCallsReached || m.calls.Load() != 1 {
		t.Fatalf("%v %v", halt, err)
	}
	for _, max := range []int{0, 65} {
		s := initialState()
		if _, err := run(t, context.Background(), m, &fakeTools{}, &memJournal{}, &s, max); errKind(err) != ErrBudget {
			t.Fatalf("max %d: %v", max, err)
		}
	}
}

func TestDuplicateAndMalformedToolsExecuteNothing(t *testing.T) {
	t.Parallel()
	for _, content := range [][]any{
		{toolUse("t1"), toolUse("t1")},
		{map[string]any{"type": "tool_use", "id": "x", "name": "unknown", "input": map[string]any{}}},
	} {
		m := &scriptModel{replies: []core.Response{resp(content, "tool_use")}}
		tools := &fakeTools{}
		s := initialState()
		if _, err := run(t, context.Background(), m, tools, &memJournal{}, &s, 2); err == nil {
			t.Fatal("expected error")
		}
		if len(tools.ids()) != 0 {
			t.Fatal("tools must not run")
		}
	}
}

func TestJournalFailureOnFinalResponseAlsoPoisonsInMemoryReuse(t *testing.T) {
	t.Parallel()
	m := &scriptModel{replies: []core.Response{resp(nil, "end_turn")}}
	s := initialState()
	j := &memJournal{fail: true, failAt: 1}
	if _, err := run(t, context.Background(), m, &fakeTools{}, j, &s, 1); errKind(err) != ErrJournal {
		t.Fatalf("got %v", err)
	}
	if _, err := run(t, context.Background(), m, &fakeTools{}, j, &s, 1); errKind(err) != ErrPendingUnknown {
		t.Fatalf("got %v", err)
	}
	if m.calls.Load() != 1 {
		t.Fatal("exactly one request")
	}
}

const warnText = "[AG Man] You have 2 API calls left in this turn. Stop starting new work: write a progress summary (what is done, findings so far, what remains and how to continue) as your reply."

func hasText(msgs []core.Message, text string) bool {
	for _, m := range msgs {
		blocks, _ := m.Content.([]any)
		for _, b := range blocks {
			if o, ok := b.(map[string]any); ok && o["text"] == text {
				return true
			}
		}
	}
	return false
}

func TestWarningBlockAppearsExactlyWhenTwoCallsRemain(t *testing.T) {
	t.Parallel()
	m := &scriptModel{replies: []core.Response{
		resp([]any{toolUse("t1")}, "tool_use"),
		resp([]any{toolUse("t2")}, "tool_use"),
		resp([]any{textBlock("summary of progress")}, "end_turn"),
	}}
	s := initialState()
	halt, err := run(t, context.Background(), m, &fakeTools{}, &memJournal{}, &s, 4)
	if err != nil || halt.Kind != HaltEndTurn {
		t.Fatalf("%v %v", halt, err)
	}
	if len(m.sent) != 3 {
		t.Fatalf("sent %d", len(m.sent))
	}
	if hasText(m.sent[0], warnText) || hasText(m.sent[1], warnText) || !hasText(m.sent[2], warnText) {
		t.Fatal("warning must appear only in the third request")
	}
	last := m.sent[2][len(m.sent[2])-1].Content.([]any)
	lastBlock := last[len(last)-1].(map[string]any)
	if lastBlock["type"] != "text" || lastBlock["text"] != warnText {
		t.Fatal("warning must be the trailing block of the last message")
	}
}

func TestTurnThatEndsEarlyNeverSeesTheWarning(t *testing.T) {
	t.Parallel()
	m := &scriptModel{replies: []core.Response{
		resp([]any{toolUse("t1")}, "tool_use"),
		resp([]any{textBlock("all done early")}, "end_turn"),
	}}
	s := initialState()
	if halt, err := run(t, context.Background(), m, &fakeTools{}, &memJournal{}, &s, 5); err != nil || halt.Kind != HaltEndTurn {
		t.Fatalf("%v %v", halt, err)
	}
	for i, sent := range m.sent {
		if hasText(sent, warnText) {
			t.Fatalf("request %d saw the warning", i)
		}
	}
}

func wrapSetup(replies []core.Response, flipInRequest, flipAfterTool bool) (*scriptModel, *fakeTools, *atomic.Bool) {
	soft := &atomic.Bool{}
	m := &scriptModel{replies: replies}
	if flipInRequest {
		m.onCall = func(n int) {
			if n == 0 {
				soft.Store(true)
			}
		}
	}
	tools := &fakeTools{}
	if flipAfterTool {
		tools.onRun = func(string) { soft.Store(true) }
	}
	return m, tools, soft
}

func TestSoftDeadlineMidBatchSkipsRemainingToolsThenAsksForASummary(t *testing.T) {
	t.Parallel()
	m, tools, soft := wrapSetup([]core.Response{
		resp([]any{toolUse("t1"), toolUse("t2")}, "tool_use"),
		resp([]any{textBlock("已完成 t1；t2 未做")}, "end_turn"),
	}, false, true)
	s := initialState()
	halt, err := RunWithWrapUp(context.Background(), codec, m, tools, &memJournal{}, &s, 5, func() bool { return false }, soft.Load)
	if err != nil || halt.Kind != HaltTimeLimit {
		t.Fatalf("%v %v", halt, err)
	}
	if !slices.Equal(tools.ids(), []string{"t1"}) {
		t.Fatalf("ran %v", tools.ids())
	}
	if m.calls.Load() != 2 {
		t.Fatal("one wrap-up request expected")
	}
	second := m.sent[1]
	last := second[len(second)-1].Content.([]any)
	if last[0].(map[string]any)["tool_use_id"] != "t1" || last[1].(map[string]any)["tool_use_id"] != "t2" {
		t.Fatal("tool results out of order")
	}
	if !strings.Contains(last[1].(map[string]any)["content"].(string), "time limit reached") {
		t.Fatal("skipped tool must be marked not executed")
	}
	if !strings.Contains(last[len(last)-1].(map[string]any)["text"].(string), "time limit") {
		t.Fatal("wrap-up note missing")
	}
	if FinalText(codec, s.Responses[len(s.Responses)-1]) != "已完成 t1；t2 未做" {
		t.Fatal("summary must be the last response")
	}
	if s.APIPending || s.ToolPending != nil {
		t.Fatal("state must be settled")
	}
}

func TestRequestInFlightWhenTheSoftDeadlinePassesIsNotCut(t *testing.T) {
	t.Parallel()
	m, tools, soft := wrapSetup([]core.Response{
		resp([]any{toolUse("t1")}, "tool_use"),
		resp([]any{textBlock("摘要")}, "end_turn"),
	}, true, false)
	s := initialState()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	halt, err := RunWithWrapUp(ctx, codec, m, tools, &memJournal{}, &s, 5, func() bool { return false }, soft.Load)
	if err != nil || halt.Kind != HaltTimeLimit {
		t.Fatalf("%v %v", halt, err)
	}
	if ctx.Err() != nil || m.cancelled.Load() {
		t.Fatal("soft deadline must not cancel anything")
	}
	if len(s.Responses) != 2 {
		t.Fatalf("responses %d", len(s.Responses))
	}
	if len(tools.ids()) != 0 {
		t.Fatal("tool requested after the soft deadline must not run")
	}
}

func TestWrapUpRequestThatStillAsksForToolsIsSettledNotExecuted(t *testing.T) {
	t.Parallel()
	m, tools, soft := wrapSetup([]core.Response{
		resp([]any{toolUse("t1")}, "tool_use"),
		resp([]any{toolUse("t2")}, "tool_use"),
	}, false, true)
	s := initialState()
	halt, err := RunWithWrapUp(context.Background(), codec, m, tools, &memJournal{}, &s, 5, func() bool { return false }, soft.Load)
	if err != nil || halt.Kind != HaltTimeLimit {
		t.Fatalf("%v %v", halt, err)
	}
	if !slices.Equal(tools.ids(), []string{"t1"}) {
		t.Fatalf("ran %v", tools.ids())
	}
	last := s.Messages[len(s.Messages)-1].Content.([]any)[0].(map[string]any)
	if last["tool_use_id"] != "t2" || !strings.Contains(last["content"].(string), "time limit reached") {
		t.Fatal("t2 must be settled as not executed")
	}
	if s.ToolPending != nil {
		t.Fatal("tool_pending must be cleared")
	}
}

func TestWithoutASoftDeadlineBehaviorIsUnchanged(t *testing.T) {
	t.Parallel()
	m, tools, _ := wrapSetup([]core.Response{resp([]any{toolUse("t1")}, "tool_use"), resp([]any{textBlock("done")}, "end_turn")}, false, false)
	s := initialState()
	halt, err := run(t, context.Background(), m, tools, &memJournal{}, &s, 5)
	if err != nil || halt.Kind != HaltEndTurn || len(tools.ids()) != 1 {
		t.Fatalf("%v %v", halt, err)
	}
}

func TestUserInterruptSettlesTheBatchInsteadOfLeavingItPending(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := &scriptModel{replies: []core.Response{resp([]any{toolUse("t1"), toolUse("t2")}, "tool_use")}}
	tools := &fakeTools{onRun: func(string) { cancel() }}
	s := initialState()
	j := &memJournal{}
	_, err := RunWithWrapUp(ctx, codec, m, tools, j, &s, 5, func() bool { return true }, func() bool { return false })
	if errKind(err) != ErrCancelled {
		t.Fatalf("got %v", err)
	}
	last := s.Messages[len(s.Messages)-1].Content.([]any)
	if len(last) != 2 {
		t.Fatalf("blocks %d", len(last))
	}
	first := last[0].(map[string]any)
	second := last[1].(map[string]any)
	if !strings.HasSuffix(first["content"].(string), "[interrupted by user]") || first["is_error"] != true {
		t.Fatal("finished tool must carry the interrupt note")
	}
	if second["content"] != "not executed: interrupted by user" {
		t.Fatalf("second %v", second["content"])
	}
	if s.ToolPending != nil {
		t.Fatal("tool_pending must be cleared so the next turn can send")
	}
	if len(j.snapshots) == 0 || j.snapshots[len(j.snapshots)-1].ToolPending != nil {
		t.Fatal("settled state must be journaled")
	}
}

func TestCancelledWithoutUserInterruptKeepsToolPending(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	m := &scriptModel{replies: []core.Response{resp([]any{toolUse("t1")}, "tool_use")}}
	tools := &fakeTools{onRun: func(string) { cancel() }}
	s := initialState()
	_, err := run(t, ctx, m, tools, &memJournal{}, &s, 5)
	if errKind(err) != ErrCancelled || s.ToolPending == nil {
		t.Fatalf("%v pending=%v", err, s.ToolPending)
	}
}

func TestJournalFailureCodesAreStableAndOnlyWriteFailureSaysJournal(t *testing.T) {
	t.Parallel()
	want := map[JournalFailure]string{
		FailCheckpointProviderMismatch: "checkpoint_provider_mismatch",
		FailCheckpointSerialize:        "checkpoint_serialize",
		FailCheckpointTooLarge:         "checkpoint_too_large",
		FailPendingStateChanged:        "pending_state_changed",
		FailEncodeFailed:               "encode_failed",
		FailInvalidQuote:               "invalid_quote",
		FailAttemptExists:              "attempt_exists",
		FailResponseTransitionMismatch: "response_transition_mismatch",
		FailFenceMismatch:              "fence_mismatch",
		FailStaleRevision:              "stale_revision",
		FailRefused:                    "refused",
		FailDBWriteFailed:              "db_write_failed",
	}
	seen := map[string]bool{}
	for f, code := range want {
		if f.Code() != code || seen[code] {
			t.Fatalf("%s", code)
		}
		seen[code] = true
		wantReason := code
		if f == FailDBWriteFailed {
			wantReason = "journal"
		}
		if f.Reason() != wantReason {
			t.Fatalf("%s reason %s", code, f.Reason())
		}
		if f != FailDBWriteFailed && core.FailureExplanation(f.Reason()) == "對話狀態無法寫入，已停止。" {
			t.Fatalf("%s must not claim the state is unwritable", code)
		}
		if core.FailureExplanation(f.Reason()) == "原因未知。" {
			t.Fatalf("%s has no explanation", code)
		}
	}
	if core.FailureExplanation(FailDBWriteFailed.Reason()) != "對話狀態無法寫入，已停止。" {
		t.Fatal("write failure text")
	}
}

var allJournalFailures = []JournalFailure{
	FailCheckpointProviderMismatch, FailCheckpointSerialize, FailCheckpointTooLarge, FailPendingStateChanged,
	FailEncodeFailed, FailInvalidQuote, FailAttemptExists, FailResponseTransitionMismatch,
	FailFenceMismatch, FailStaleRevision, FailRefused, FailDBWriteFailed,
}

func TestEveryJournalFailureHasAHumanMessageAndOnlyAWriteFailureSaysStateUnwritable(t *testing.T) {
	t.Parallel()
	for _, f := range allJournalFailures {
		msg := core.FailureExplanation(f.Reason())
		if msg == "原因未知。" {
			t.Fatalf("%s has no message", f)
		}
		if strings.Contains(msg, "對話狀態無法寫入") != (f == FailDBWriteFailed) {
			t.Fatalf("%s: %s", f, msg)
		}
	}
}

func TestDBErrorsAreClassifiedSoOnlyRealWriteFailuresAreDBWriteFailed(t *testing.T) {
	t.Parallel()
	if dbFailure(db.ErrStaleRevision) != FailStaleRevision {
		t.Fatal("stale revision")
	}
	if dbFailure(&db.StaleFence{}) != FailFenceMismatch {
		t.Fatal("stale fence")
	}
	if dbFailure(fmt.Errorf("checkpoint cas: %w", db.ErrStaleRevision)) != FailStaleRevision {
		t.Fatal("wrapped stale revision")
	}
	if dbFailure(errors.New("disk I/O error")) != FailDBWriteFailed {
		t.Fatal("other errors")
	}
}

type failingJournal struct{ f JournalFailure }

func (j failingJournal) Save(context.Context, *core.State) error { return j.f }

func TestInjectedJournalFailuresKeepTheirReasonAndPoisonTheState(t *testing.T) {
	t.Parallel()
	for _, f := range allJournalFailures {
		s := core.State{}
		err := checkpoint(context.Background(), failingJournal{f}, &s)
		var re *RunError
		if !errors.As(err, &re) || re.Kind != ErrJournal || re.Journal != f {
			t.Fatalf("%s: %v", f, err)
		}
		if !s.APIPending {
			t.Fatalf("%s: the in-memory transcript must not be reusable", f)
		}
	}
}
