package judge

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func favourLLM(t *testing.T, store *db.CoreStore, a, b float64) *scriptedLLM {
	t.Helper()
	return &scriptedLLM{reply: func(map[string]any) ([]byte, error) {
		return []byte(`{"model":"jev-1.14.0","answers":{"q1_a":{"noul":` + ftoa(a) + `},"q1_b":{"noul":` + ftoa(b) + `}}}`), nil
	}}
}

func twoOptionInput() map[string]any {
	return askInput(map[string]any{"question": "選哪個？", "options": []any{map[string]any{"label": "內網"}, map[string]any{"label": "公網"}}})
}

func askOnce(t *testing.T, svc *Service, deps AskDeps, cfg Config, run, tool string, input map[string]any) bool {
	t.Helper()
	cur, err := svc.currentPrompt(context.Background(), "bot-ask", run)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := svc.AskContext(context.Background(), cfg, deps, "bot-ask", run, tool, input, cur)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestAStoredHintIsNotServedToALaterTurn(t *testing.T) {
	llm := favourLLM(t, nil, 0.9, 0.2)
	svc, store, _ := newRig(t, llm)
	seedAskRun(t, store, "turn-1")
	deps := &askDeps{fakeDeps: &fakeDeps{keyReady: true}, pending: true}
	cfg := cfgFor(true, "P1")
	if !askOnce(t, svc, deps, cfg, "run-ask", "tu-1", twoOptionInput()) {
		t.Fatal("first ask should land")
	}
	mustExec(t, store, "UPDATE turns SET status = 'completed' WHERE id = 'turn-1'")
	seedQueuedTurn(t, store, "turn-2", "bot-ask")
	mustExec(t, store, "UPDATE turns SET status = 'in_flight', run_id = 'run-ask', prompt_text = '下一則' WHERE id = 'turn-2'")
	bot := db.Bot{ID: "bot-ask", ProjectID: "P1", Kind: "claude"}
	if hint := svc.HintFor(context.Background(), cfg, deps, nil, bot, "run-ask", "tu-1", twoOptionInput(), true); hint != nil {
		t.Fatalf("later turn got hint %v", hint)
	}
}

type askRow struct {
	id      string
	matched string
	errMsg  *string
	model   *string
	ms      *int64
	tokens  *int64
}

func askRowOf(t *testing.T, store *db.CoreStore) askRow {
	t.Helper()
	var out askRow
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT id, matched_line, error, model, ms, input_tokens FROM judge_shadow WHERE regex_verdict = 'ask_option'")
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return errors.New("no ask_option row")
		}
		return rows.Scan(&out.id, &out.matched, &out.errMsg, &out.model, &out.ms, &out.tokens)
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAStaleFinalCheckKeepsTheModelTimingAndTokens(t *testing.T) {
	llm := &scriptedLLM{reply: func(map[string]any) ([]byte, error) {
		return []byte(`{"model":"jev-1.14.0","usage":{"input_tokens":77},"answers":{"q1_a":{"noul":0.9},"q1_b":{"noul":0.2}}}`), nil
	}}
	svc, store, _ := newRig(t, llm)
	seedAskRun(t, store, "turn-1")
	deps := &askDeps{fakeDeps: &fakeDeps{keyReady: true}, pending: true}
	if !askOnce(t, svc, deps, cfgFor(true, "P1"), "run-ask", "tu-1", twoOptionInput()) {
		t.Fatal("ask should land")
	}
	landed := askRowOf(t, store)
	if landed.model == nil || landed.ms == nil || landed.tokens == nil || *landed.tokens != 77 {
		t.Fatalf("landed row = %+v", landed)
	}
	if err := svc.markAskStale(context.Background(), landed.id, "tu-1"); err != nil {
		t.Fatal(err)
	}
	stale := askRowOf(t, store)
	if stale.matched != `{"tool_use_id":"tu-1"}` || stale.errMsg == nil || *stale.errMsg != "stale" {
		t.Fatalf("stale row matched/error = %q / %v", stale.matched, stale.errMsg)
	}
	if stale.model == nil || *stale.model != "jev-1.14.0" || stale.ms == nil || *stale.ms != *landed.ms || stale.tokens == nil || *stale.tokens != 77 {
		t.Fatalf("stale row lost model/ms/input_tokens: %+v", stale)
	}
}

type countingDeps struct {
	*fakeDeps
	reads int
}

func (c *countingDeps) QuestionPending(context.Context, db.Bot, db.Run, string) bool {
	c.reads++
	return true
}

func TestTheQuestionIsReadOncePerSegmentAndNotAgainWithinOne(t *testing.T) {
	svc, store, _ := newRig(t, favourLLM(t, nil, 0.9, 0.2))
	seedAskRun(t, store, "turn-1")
	deps := &countingDeps{fakeDeps: &fakeDeps{keyReady: true}}
	if !askOnce(t, svc, deps, cfgFor(true, "P1"), "run-ask", "tu-1", twoOptionInput()) {
		t.Fatal("ask should land")
	}
	if deps.reads != 2 {
		t.Fatalf("QuestionPending reads = %d, want 2 (one before reserve shared with the check after it, one after the HTTP call shared with the check after the write)", deps.reads)
	}
}

func TestAnOldRunNeverBorrowsTheNewRunsPrompt(t *testing.T) {
	svc, store, _ := newRig(t, favourLLM(t, nil, 0.9, 0.2))
	seedAskRun(t, store, "turn-old")
	mustExec(t, store, "UPDATE runs SET state = 'exited' WHERE id = 'run-ask'")
	seedRun(t, store, "run-new", "bot-ask", "running", "idle", "pane-new", "")
	seedQueuedTurn(t, store, "turn-new", "bot-ask")
	mustExec(t, store, "UPDATE turns SET status = 'in_flight', run_id = 'run-new', prompt_text = '新的指示' WHERE id = 'turn-new'")
	cur, err := svc.currentPrompt(context.Background(), "bot-ask", "run-ask")
	if err != nil || cur == nil || cur.turnID != "turn-old" || cur.prompt != "選內網" {
		t.Fatalf("old run prompt = %+v, %v", cur, err)
	}
}

func TestStaleQuestionsNeverPublishAfterTheHTTPGate(t *testing.T) {
	var store *db.CoreStore
	llm := &scriptedLLM{}
	llm.reply = func(map[string]any) ([]byte, error) {
		mustExec(t, store, "UPDATE turns SET status = 'completed' WHERE id = 'turn-stale'")
		seedQueuedTurn(t, store, "turn-later", "bot-ask")
		mustExec(t, store, "UPDATE turns SET status = 'in_flight', run_id = 'run-ask', prompt_text = '更新的指示' WHERE id = 'turn-later'")
		return []byte(`{"answers":{"q1_a":{"noul":0.9},"q1_b":{"noul":0.2}}}`), nil
	}
	svc, st, _ := newRig(t, llm)
	store = st
	seedAskRun(t, store, "turn-stale")
	deps := &askDeps{fakeDeps: &fakeDeps{keyReady: true}, pending: true}
	cfg := cfgFor(true, "P1")
	if askOnce(t, svc, deps, cfg, "run-ask", "tu-s", twoOptionInput()) {
		t.Fatal("stale answer must not publish")
	}
	if len(deps.events) != 0 {
		t.Fatalf("events = %v", deps.events)
	}
	if p, _ := svc.LookupAsk(context.Background(), "run-ask", "tu-s"); p.Kind == AskHint {
		t.Fatal("stale answer served as a hint")
	}
}

func TestACloseOrLowFavouriteCarriesNoSuggestion(t *testing.T) {
	svc, store, _ := newRig(t, favourLLM(t, nil, 0.85, 0.8))
	seedAskRun(t, store, "turn-close")
	deps := &askDeps{fakeDeps: &fakeDeps{keyReady: true}, pending: true}
	cfg := cfgFor(true, "P1")
	if !askOnce(t, svc, deps, cfg, "run-ask", "tu-c", twoOptionInput()) {
		t.Fatal("answer should land even without a suggestion")
	}
	p, err := svc.LookupAsk(context.Background(), "run-ask", "tu-c")
	if err != nil || p.Kind != AskHint {
		t.Fatalf("lookup = %+v, %v", p, err)
	}
	q := p.Hint["questions"].([]any)[0].(map[string]any)
	if q["suggested"] != nil {
		t.Fatalf("suggested = %v, want none", q["suggested"])
	}
}

func TestDisabledUnlistedAndHandedOffProjectsSendNothing(t *testing.T) {
	llm := favourLLM(t, nil, 0.9, 0.2)
	svc, store, _ := newRig(t, llm)
	seedAskRun(t, store, "turn-gate")
	deps := &askDeps{fakeDeps: &fakeDeps{keyReady: true}, pending: true}
	for _, cfg := range []Config{cfgFor(false, "P1"), cfgFor(true, "OTHER")} {
		if askOnce(t, svc, deps, cfg, "run-ask", "tu-g", twoOptionInput()) {
			t.Fatalf("gated config %+v asked", cfg)
		}
	}
	if llm.count() != 0 {
		t.Fatalf("jev calls = %d, want 0", llm.count())
	}
	mustExec(t, store, "UPDATE projects SET handed_off_to = 'elsewhere' WHERE id = 'P1'")
	if askOnce(t, svc, deps, cfgFor(true, "P1"), "run-ask", "tu-h", twoOptionInput()) || llm.count() != 0 {
		t.Fatal("handed-off project asked")
	}
}

func TestAnExhaustedFuseMeansNoRequest(t *testing.T) {
	llm := favourLLM(t, nil, 0.9, 0.2)
	svc, store, _ := newRig(t, llm)
	seedAskRun(t, store, "turn-fuse")
	deps := &askDeps{fakeDeps: &fakeDeps{keyReady: true}, pending: true}
	cfg := cfgFor(true, "P1")
	cfg.MaxPerHour = 0
	if askOnce(t, svc, deps, cfg, "run-ask", "tu-f", twoOptionInput()) || llm.count() != 0 {
		t.Fatal("exhausted fuse still asked")
	}
}

func TestAMultiSelectOnlyToolUseIsNotAskedAndANewToolUseIsAskedAgain(t *testing.T) {
	llm := favourLLM(t, nil, 0.9, 0.2)
	svc, store, _ := newRig(t, llm)
	seedAskRun(t, store, "turn-multi")
	deps := &askDeps{fakeDeps: &fakeDeps{keyReady: true}, pending: true}
	cfg := cfgFor(true, "P1")
	multi := askInput(map[string]any{"question": "多選", "multiSelect": true, "options": []any{map[string]any{"label": "a"}, map[string]any{"label": "b"}}})
	if askOnce(t, svc, deps, cfg, "run-ask", "tu-m", multi) || llm.count() != 0 {
		t.Fatal("multi-select asked")
	}
	if !askOnce(t, svc, deps, cfg, "run-ask", "tu-x", twoOptionInput()) || !askOnce(t, svc, deps, cfg, "run-ask", "tu-y", twoOptionInput()) {
		t.Fatal("new tool uses should be asked")
	}
	if llm.count() != 2 {
		t.Fatalf("calls = %d, want 2", llm.count())
	}
}

func TestNoPromptToGoByMeansNoRequest(t *testing.T) {
	llm := favourLLM(t, nil, 0.9, 0.2)
	svc, store, _ := newRig(t, llm)
	seedAskRun(t, store, "turn-empty")
	mustExec(t, store, "UPDATE turns SET prompt_text = '   ' WHERE id = 'turn-empty'")
	deps := &askDeps{fakeDeps: &fakeDeps{keyReady: true}, pending: true}
	cur, err := svc.currentPrompt(context.Background(), "bot-ask", "run-ask")
	if err != nil {
		t.Fatal(err)
	}
	if cur != nil {
		t.Fatalf("current = %+v, want none", cur)
	}
	if askOnce(t, svc, deps, cfgFor(true, "P1"), "run-ask", "tu-e", twoOptionInput()) || llm.count() != 0 {
		t.Fatal("asked without a prompt")
	}
}

func TestStoredAskHintPreservesRustNumbers(t *testing.T) {
	llm := favourLLM(t, nil, 0.9, 0.2)
	svc, store, _ := newRig(t, llm)
	seedAskRun(t, store, "turn-1")
	deps := &askDeps{fakeDeps: &fakeDeps{keyReady: true}, pending: true}
	if !askOnce(t, svc, deps, cfgFor(true, "P1"), "run-ask", "tu-1", twoOptionInput()) {
		t.Fatal("first ask should land")
	}
	mustExec(t, store, `UPDATE judge_shadow SET matched_line=json_set(matched_line, '$.questions', json('[{"count":9007199254740993,"score":0.00048699999999999997}]')) WHERE regex_verdict='ask_option'`)
	pending, err := svc.LookupAsk(t.Context(), "run-ask", "tu-1")
	if err != nil || pending.Kind != AskHint {
		t.Fatalf("missing stored hint: %v", err)
	}
	got, err := serdejson.MarshalSortedString(pending.Hint["questions"])
	if err != nil || got != `[{"count":9007199254740993,"score":0.000487}]` {
		t.Fatalf("stored hint lost Rust numbers: %s, %v", got, err)
	}
}
