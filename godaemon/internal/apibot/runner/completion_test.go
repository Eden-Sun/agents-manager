package runner

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type recEvents struct {
	mu       sync.Mutex
	messages []db.Message
	turns    []string
	statuses []string
}

func (e *recEvents) EmitMessageAdded(_ context.Context, _ string, m db.Message) {
	e.mu.Lock()
	e.messages = append(e.messages, m)
	e.mu.Unlock()
}

func (e *recEvents) EmitTurn(_ context.Context, turn string) {
	e.mu.Lock()
	e.turns = append(e.turns, turn)
	e.mu.Unlock()
}

func (e *recEvents) BotStatusChanged(_ context.Context, bot string) error {
	e.mu.Lock()
	e.statuses = append(e.statuses, bot)
	e.mu.Unlock()
	return nil
}

type compFixture struct {
	*adapterFixture
	key      TurnKey
	identity core.AdapterIdentity
	events   *recEvents
}

func checkpointOf(t *testing.T, pending bool) db.Checkpoint {
	t.Helper()
	cp, err := db.NewCheckpoint(map[string]any{
		"messages":           []any{map[string]any{"role": "user", "content": "fixture"}},
		"responses":          []any{},
		"api_pending":        pending,
		"tool_pending":       nil,
		"completed_tool_ids": []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return cp
}

func newCompFixture(t *testing.T, withReservation bool) *compFixture {
	t.Helper()
	store, _ := testdb.ShadowStore(t, baseSeed)
	f := &adapterFixture{t: t, store: store}
	id := testIdentity()
	fence := db.Fence{Session: id.SessionID, Bot: id.BotID, Run: id.RunID, Turn: id.TurnID, Generation: 1}
	ctx := context.Background()
	if err := db.APIBotCreate(ctx, store, fence, checkpointOf(t, false)); err != nil {
		t.Fatal(err)
	}
	if withReservation {
		attempt := db.Attempt{ID: "completion-reservation", Ordinal: 0, RequestHash: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Speed: "fast", ReservedMicrousd: 140, PricingVersion: "fixture-v1"}
		if _, err := db.APIBotReserve(ctx, store, fence, attempt, checkpointOf(t, true), 1000, 10); err != nil {
			t.Fatal(err)
		}
	}
	return &compFixture{adapterFixture: f, key: TurnKey{BotID: "b", RunID: "r", TurnID: "t"}, identity: id, events: &recEvents{}}
}

func finalAnswer() core.Response {
	return resp([]any{
		textBlock("final"),
		map[string]any{"type": "thinking", "thinking": "private reasoning", "signature": "private signature"},
		textBlock(" answer"),
		map[string]any{"type": "tool_use", "id": "private-tool", "input": map[string]any{"command": "private payload"}},
		map[string]any{"type": "unknown", "payload": "private extension"},
	}, "end_turn")
}

func (f *compFixture) messageRows() []map[string]any {
	return f.query("SELECT role,content,source FROM messages WHERE turn_id=? ORDER BY rowid", f.key.TurnID)
}

func (f *adapterFixture) one(query string, args ...any) any {
	f.t.Helper()
	rows := f.query(query, args...)
	if len(rows) != 1 {
		f.t.Fatalf("%s: %d rows", query, len(rows))
	}
	for _, v := range rows[0] {
		return v
	}
	return nil
}

func (f *compFixture) durableItem() core.Pending {
	f.t.Helper()
	rev := f.one("SELECT revision FROM api_bot_sessions WHERE id='s'").(int64)
	payload, err := core.VisiblePayload(FinalText(codec, finalAnswer()))
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := core.Save(context.Background(), f.store, f.identity, rev, payload); err != nil {
		f.t.Fatal(err)
	}
	stored, err := core.Load(context.Background(), f.store, f.identity)
	if err != nil || stored == nil {
		f.t.Fatalf("load %v", err)
	}
	return stored.Item
}

type failingConn struct{ db.CoreConn }

func (c failingConn) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if strings.Contains(query, "api_bot_join_receipts") {
		return nil, errors.New("synthetic receipt fault")
	}
	return c.CoreConn.ExecContext(ctx, query, args...)
}

func TestFinalTextProjectionExcludesNonTextProviderBlocks(t *testing.T) {
	t.Parallel()
	if got := FinalText(codec, finalAnswer()); got != "final answer" {
		t.Fatalf("got %q", got)
	}
}

func TestDurableReceiptAndCompletionRollbackTogetherThenApplyOnce(t *testing.T) {
	t.Parallel()
	f := newCompFixture(t, true)
	item := f.durableItem()
	var committed *Committed
	faulted := f.store.Write(context.Background(), func(q db.CoreConn) error {
		return consumeInTx(context.Background(), failingConn{q}, f.key, item, &committed)
	})
	if faulted == nil || committed != nil {
		t.Fatalf("a failed receipt apply must fail the transaction: %v", faulted)
	}
	if f.one("SELECT status FROM turns WHERE id='t'") != "in_flight" || f.one("SELECT state FROM api_bot_attempts WHERE id='completion-reservation'") != "reserved" {
		t.Fatal("turn and attempt must roll back")
	}
	if len(f.messageRows()) != 0 || f.one("SELECT state FROM api_bot_join_receipts") != "pending" {
		t.Fatal("message and receipt must roll back")
	}
	out, err := ConsumeReceipt(context.Background(), f.store, f.key, item)
	if err != nil || out.Committed == nil {
		t.Fatalf("%v %v", out, err)
	}
	probe, err := ProbeAfterJoin(context.Background(), f.store, f.identity, item.Payload)
	if err != nil || probe.Kind != ProbeApplied {
		t.Fatalf("%v %v", probe, err)
	}
	again, err := StoreDurableAfterJoin(context.Background(), f.store, f.key, f.identity, item.Payload)
	if err != nil || again.Committed == nil {
		t.Fatalf("%v %v", again, err)
	}
	if len(f.messageRows()) != 1 {
		t.Fatal("exactly one assistant message")
	}
	rows := f.query("SELECT state,estimated_microusd,reserved_microusd FROM api_bot_attempts WHERE id='completion-reservation'")
	if rows[0]["state"] != "unknown" || rows[0]["estimated_microusd"] != nil || rows[0]["reserved_microusd"] != int64(140) {
		t.Fatalf("cost %v", rows)
	}
}

func TestDurableReceiptStopExpiryAndOwnerChangeOnlyFenceTheOldReceipt(t *testing.T) {
	t.Parallel()
	for _, mutation := range []string{
		"UPDATE runs SET state='stopping'",
		"UPDATE api_bot_sessions SET revision=revision+1",
		"UPDATE api_bot_sessions SET generation=generation+1",
		"UPDATE api_bot_sessions SET expires_at='2000-01-01T00:00:00Z'",
		"UPDATE api_bot_sessions SET owner_turn_id=NULL",
	} {
		t.Run(mutation, func(t *testing.T) {
			f := newCompFixture(t, true)
			item := f.durableItem()
			f.exec(mutation)
			snapshot := func() []map[string]any {
				return f.query("SELECT r.state,t.status,a.state AS astate,a.reserved_microusd FROM runs r JOIN turns t ON t.run_id=r.id JOIN api_bot_attempts a ON a.turn_id=t.id WHERE t.id='t'")
			}
			before := snapshot()
			out, err := ConsumeReceipt(context.Background(), f.store, f.key, item)
			if err != nil || !out.Fenced {
				t.Fatalf("%v %v", out, err)
			}
			after := snapshot()
			if !sameJSON(before, after) {
				t.Fatalf("%v != %v", before, after)
			}
			if f.one("SELECT state FROM api_bot_join_receipts") != "fenced" || len(f.messageRows()) != 0 {
				t.Fatal("receipt must be fenced and nothing written")
			}
		})
	}
}

func TestDurableReceiptMismatchedIdentityRevisionOutcomeOrTextCannotSettle(t *testing.T) {
	t.Parallel()
	for field := 0; field < 6; field++ {
		f := newCompFixture(t, true)
		item := f.durableItem()
		switch field {
		case 0:
			item.Identity.BotID = "other"
		case 1:
			item.Identity.RunID = "other"
		case 2:
			item.Identity.TurnID = "other"
		case 3:
			item.Revision++
		case 4:
			p, err := core.EndedPayload(core.JoinFailed)
			if err != nil {
				t.Fatal(err)
			}
			item.Payload = p
		default:
			p, _ := core.VisiblePayload("wrong visible text")
			item.Payload = p
		}
		out, err := ConsumeReceipt(context.Background(), f.store, f.key, item)
		if err == nil && out.Committed != nil {
			t.Fatalf("field %d committed", field)
		}
		if f.one("SELECT status FROM turns WHERE id='t'") != "in_flight" ||
			f.one("SELECT state FROM api_bot_attempts WHERE id='completion-reservation'") != "reserved" ||
			f.one("SELECT state FROM api_bot_join_receipts") != "pending" || len(f.messageRows()) != 0 {
			t.Fatalf("field %d changed durable state", field)
		}
	}
}

func TestAppliedReceiptProofRequiresExactVisibleMessageAndLiveOwner(t *testing.T) {
	t.Parallel()
	f := newCompFixture(t, true)
	item := f.durableItem()
	if _, err := ConsumeReceipt(context.Background(), f.store, f.key, item); err != nil {
		t.Fatal(err)
	}
	probe := func() ProbeKind {
		p, err := ProbeAfterJoin(context.Background(), f.store, f.identity, item.Payload)
		if err != nil {
			t.Fatal(err)
		}
		return p.Kind
	}
	if probe() != ProbeApplied {
		t.Fatal("must be applied")
	}
	f.exec("UPDATE messages SET content='mismatched' WHERE turn_id='t'")
	if probe() != ProbeUnconfirmed {
		t.Fatal("mismatched text must be unconfirmed")
	}
	f.exec("UPDATE messages SET content='final answer' WHERE turn_id='t'")
	f.exec("UPDATE runs SET state='stopping' WHERE id='r'")
	if probe() != ProbeUnconfirmed || len(f.messageRows()) != 1 {
		t.Fatal("stopped owner must be unconfirmed")
	}
}

func TestAmbiguousReadErrorKeepsDurablePendingAndReservedCost(t *testing.T) {
	t.Parallel()
	f := newCompFixture(t, true)
	item := f.durableItem()
	dead, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ProbeAfterJoin(dead, f.store, f.identity, item.Payload); err == nil {
		t.Fatal("a failed read must be an error")
	}
	if f.one("SELECT state FROM api_bot_join_receipts") != "pending" ||
		f.one("SELECT state FROM api_bot_attempts WHERE id='completion-reservation'") != "reserved" || len(f.messageRows()) != 0 {
		t.Fatal("durable state must be untouched")
	}
}

func TestPendingReceiptWithPreexistingAssistantCannotInsertASecondMessage(t *testing.T) {
	t.Parallel()
	f := newCompFixture(t, true)
	item := f.durableItem()
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('preexisting','c','t','assistant','existing reply','transcript',?)", db.Now())
	if _, err := ConsumeReceipt(context.Background(), f.store, f.key, item); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("got %v", err)
	}
	probe, err := ProbeAfterJoin(context.Background(), f.store, f.identity, item.Payload)
	if err != nil || probe.Kind != ProbeUnconfirmed {
		t.Fatalf("%v %v", probe, err)
	}
	if len(f.messageRows()) != 1 || f.one("SELECT status FROM turns WHERE id='t'") != "in_flight" ||
		f.one("SELECT state FROM api_bot_attempts WHERE id='completion-reservation'") != "reserved" ||
		f.one("SELECT state FROM api_bot_join_receipts") != "pending" {
		t.Fatal("nothing may change")
	}
}

func TestPostFailureNoticeShowsHTTPErrorDetailsOrFallsBackToStatus(t *testing.T) {
	t.Parallel()
	f := newCompFixture(t, false)
	kind, msg, rid := "invalid_request_error", "prompt is too long", "req_123xyz"
	reason := core.FormatHTTPFailureReason(400, &kind, &msg, &rid)
	PostFailureNotice(context.Background(), f.store, f.events, f.key, reason)
	text := f.one("SELECT content FROM messages WHERE turn_id='t' ORDER BY created_at DESC LIMIT 1").(string)
	for _, want := range []string{"api_http_400", "invalid_request_error", "prompt is too long", "req_123xyz"} {
		if !strings.Contains(text, want) {
			t.Fatalf("%q missing from %q", want, text)
		}
	}
	if len(f.events.messages) != 1 {
		t.Fatal("message_added must be emitted")
	}
	f2 := newCompFixture(t, false)
	PostFailureNotice(context.Background(), f2.store, f2.events, f2.key, core.FormatHTTPFailureReason(502, nil, nil, nil))
	text2 := f2.one("SELECT content FROM messages WHERE turn_id='t' ORDER BY created_at DESC LIMIT 1").(string)
	if text2 != "⚠ 這一回合失敗（api_http_502）：Anthropic API 回了錯誤狀態碼（HTTP 502）。" {
		t.Fatalf("got %q", text2)
	}
}

func TestStoreDurableAfterJoinCommitsTheReplyAndTheTurnTogether(t *testing.T) {
	t.Parallel()
	f := newCompFixture(t, true)
	payload, _ := core.VisiblePayload("final answer")
	out, err := StoreDurableAfterJoin(context.Background(), f.store, f.key, f.identity, payload)
	if err != nil || out.Committed == nil || out.Committed.Message == nil {
		t.Fatalf("%v %v", out, err)
	}
	if f.one("SELECT status FROM turns WHERE id='t'") != "completed" {
		t.Fatal("turn must be completed")
	}
	rows := f.messageRows()
	if len(rows) != 1 || rows[0]["role"] != "assistant" || rows[0]["content"] != "final answer" || rows[0]["source"] != "transcript" {
		t.Fatalf("messages %v", rows)
	}
	EmitAfterCommit(context.Background(), f.events, f.key, *out.Committed)
	if len(f.events.messages) != 1 || len(f.events.turns) != 1 || f.events.turns[0] != "t" {
		t.Fatalf("events %v %v", f.events.messages, f.events.turns)
	}
}

func TestStoreDurableAfterJoinFailedOutcomeFailsTheTurnWithoutAMessage(t *testing.T) {
	t.Parallel()
	f := newCompFixture(t, true)
	payload, _ := core.EndedPayload(core.JoinFailed)
	out, err := StoreDurableAfterJoin(context.Background(), f.store, f.key, f.identity, payload)
	if err != nil || out.Committed == nil || out.Committed.Message != nil {
		t.Fatalf("%v %v", out, err)
	}
	if f.one("SELECT status FROM turns WHERE id='t'") != "failed" || len(f.messageRows()) != 0 {
		t.Fatal("turn must fail without a message")
	}
}

func TestConcurrentStoresOfTheSameJoinCommitExactlyOneMessage(t *testing.T) {
	t.Parallel()
	f := newCompFixture(t, true)
	payload, _ := core.VisiblePayload("final answer")
	var wg sync.WaitGroup
	var mu sync.Mutex
	committed := 0
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := StoreDurableAfterJoin(context.Background(), f.store, f.key, f.identity, payload)
			if err == nil && out.Committed != nil {
				mu.Lock()
				committed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if committed < 1 || len(f.messageRows()) != 1 || f.one("SELECT status FROM turns WHERE id='t'") != "completed" {
		t.Fatalf("committed %d messages %d", committed, len(f.messageRows()))
	}
}

func TestCompletionOwnerIsCurrentTracksTheLiveOwner(t *testing.T) {
	t.Parallel()
	f := newCompFixture(t, false)
	ok, err := CompletionOwnerIsCurrent(context.Background(), f.store, f.key, f.identity)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	other := f.key
	other.TurnID = "other"
	if ok, _ := CompletionOwnerIsCurrent(context.Background(), f.store, other, f.identity); ok {
		t.Fatal("a different turn is not the owner")
	}
	f.exec("UPDATE runs SET state='stopping' WHERE id='r'")
	if ok, _ := CompletionOwnerIsCurrent(context.Background(), f.store, f.key, f.identity); ok {
		t.Fatal("a stopping run is not current")
	}
}

func TestSetRunAgentStatusWritesOnlyChangesAndPushesOnce(t *testing.T) {
	t.Parallel()
	f := newCompFixture(t, false)
	SetRunAgentStatus(context.Background(), f.store, f.events, "b", "r", "working")
	SetRunAgentStatus(context.Background(), f.store, f.events, "b", "r", "working")
	if f.one("SELECT agent_status FROM runs WHERE id='r'") != "working" || len(f.events.statuses) != 1 {
		t.Fatalf("statuses %v", f.events.statuses)
	}
	SetRunAgentStatus(context.Background(), f.store, f.events, "b", "r", "idle")
	if f.one("SELECT agent_status FROM runs WHERE id='r'") != "idle" || len(f.events.statuses) != 2 {
		t.Fatal("idle must be written and pushed")
	}
	f.exec("UPDATE runs SET state='stopped' WHERE id='r'")
	SetRunAgentStatus(context.Background(), f.store, f.events, "b", "r", "working")
	if f.one("SELECT agent_status FROM runs WHERE id='r'") != "idle" || len(f.events.statuses) != 2 {
		t.Fatal("a dead run must not change")
	}
}

func TestSystemNoticesLandInTheConversationAndEmit(t *testing.T) {
	t.Parallel()
	f := newCompFixture(t, false)
	PostCapNotice(context.Background(), f.store, f.events, f.key, 12)
	PostTimeLimitNotice(context.Background(), f.store, f.events, f.key, 1800)
	PostCompactionNotice(context.Background(), f.store, f.events, f.key, "對話已由 API 壓縮")
	PostModelSwitchNotice(context.Background(), f.store, f.events, f.key, "已換模型")
	rows := f.query("SELECT role,source,content FROM messages WHERE turn_id='t' ORDER BY rowid")
	if len(rows) != 4 || len(f.events.messages) != 4 {
		t.Fatalf("rows %d events %d", len(rows), len(f.events.messages))
	}
	for _, r := range rows {
		if r["role"] != "system" || r["source"] != "system" {
			t.Fatalf("row %v", r)
		}
	}
	if rows[0]["content"] != "已達本回合 API 呼叫上限（12 次），回覆 continue 可接著做。" ||
		rows[1]["content"] != "已達本回合時間上限（1800 秒），模型已停止動作並寫出摘要；回覆 continue 可接著做。時間上限可在 claude-api 設定調整。" {
		t.Fatalf("texts %v %v", rows[0]["content"], rows[1]["content"])
	}
	missing := TurnKey{BotID: "b", RunID: "r", TurnID: "missing"}
	PostCapNotice(context.Background(), f.store, f.events, missing, 3)
	if len(f.events.messages) != 4 {
		t.Fatal("a notice for a missing turn must not emit")
	}
}

func TestCompactionNoteUsesTheWholeContextBeforeAndAfterNotJustUncachedInput(t *testing.T) {
	t.Parallel()
	usage := map[string]any{"input_tokens": 2, "iterations": []any{
		map[string]any{"type": "compaction", "input_tokens": 36, "cache_read_input_tokens": 20653, "cache_creation_input_tokens": 120964},
		map[string]any{"type": "message", "input_tokens": 2, "cache_read_input_tokens": 20653, "cache_creation_input_tokens": 5522},
	}}
	note, ok := CompactionNote(usage, true)
	if !ok || note != "對話已由 API 壓縮（約 141653 tokens → 26177 tokens）" {
		t.Fatalf("got %q", note)
	}
}

func TestWithoutReliableNumbersTheNoteHasNoNumbersAndNoCompactionMeansNoNote(t *testing.T) {
	t.Parallel()
	note, ok := CompactionNote(map[string]any{"iterations": []any{map[string]any{"type": "compaction"}}}, true)
	if !ok || note != "對話已由 API 壓縮" {
		t.Fatalf("got %q", note)
	}
	if note, ok := CompactionNote(map[string]any{}, true); !ok || note != "對話已由 API 壓縮" {
		t.Fatalf("got %q", note)
	}
	if _, ok := CompactionNote(map[string]any{"iterations": []any{map[string]any{"type": "message", "input_tokens": 5}}}, false); ok {
		t.Fatal("no compaction means no note")
	}
}

func TestFailureNoticeFallsBackForUnknownReasons(t *testing.T) {
	t.Parallel()
	if got := FailureNoticeText("totally_new"); got != "⚠ 這一回合失敗（totally_new）：原因未知。" {
		t.Fatalf("got %q", got)
	}
	if got := FailureNoticeText("api_total_cap_reached:cap=1:spent=0.95"); got != "⚠ 這一回合失敗（api_total_cap_reached）：已達總花費上限 $1（已花 $0.95）" {
		t.Fatalf("got %q", got)
	}
	_ = time.Second
}
