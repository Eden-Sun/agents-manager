package judge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type askDeps struct {
	*fakeDeps
	pending bool
}

func (a *askDeps) QuestionPending(context.Context, db.Bot, db.Run, string) bool {
	return a.pending
}

func askInput(questions ...any) map[string]any {
	return map[string]any{"questions": questions}
}

func plainOpts(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = map[string]any{"label": "選項" + string(rune('0'+i)), "description": "說明"}
	}
	return out
}

func TestASuggestionNeedsBothTheFloorAndTheMargin(t *testing.T) {
	cases := []struct {
		scores []float64
		want   bool
		at     int
	}{
		{[]float64{0.9, 0.2}, true, 0},
		{[]float64{0.2, 0.9, 0.1}, true, 1},
		{[]float64{0.7, 0.55}, true, 0},
		{[]float64{0.95, 0.8}, true, 0},
		{[]float64{0.69, 0.1}, false, 0},
		{[]float64{0.7, 0.56}, false, 0},
		{[]float64{0.85, 0.8}, false, 0},
		{[]float64{0.9, 0.9}, false, 0},
		{[]float64{0.4, 0.3, 0.2}, false, 0},
		{[]float64{0.9}, false, 0},
		{nil, false, 0},
	}
	for _, c := range cases {
		at, ok := Suggest(c.scores)
		if ok != c.want || (ok && at != c.at) {
			t.Fatalf("Suggest(%v) = %d, %v; want %d, %v", c.scores, at, ok, c.at, c.want)
		}
	}
}

func TestOnlySingleSelectQuestionsWithTwoToEightOptionsAreAsked(t *testing.T) {
	got := Askable(askInput(
		map[string]any{"question": "多選", "multiSelect": true, "options": plainOpts(3)},
		map[string]any{"question": "單選", "multiSelect": false, "options": plainOpts(3)},
		map[string]any{"question": "只有一個", "options": plainOpts(1)},
		map[string]any{"question": "太多", "options": plainOpts(9)},
		map[string]any{"question": "  ", "options": plainOpts(2)},
		map[string]any{"question": "沒標 multiSelect 算單選", "options": plainOpts(2)},
		map[string]any{"question": "選項缺 label", "options": []any{map[string]any{"description": "x"}, map[string]any{"label": "y"}}},
	))
	if len(got) != 1 || got[0].Index != 1 || got[0].Question != "單選" || len(got[0].Options) != 3 {
		t.Fatalf("askable = %+v", got)
	}
	five := askInput(
		map[string]any{"question": "a", "options": plainOpts(2)}, map[string]any{"question": "b", "options": plainOpts(2)},
		map[string]any{"question": "c", "options": plainOpts(2)}, map[string]any{"question": "d", "options": plainOpts(2), "multiSelect": true},
		map[string]any{"question": "第五題", "options": plainOpts(2)},
	)
	if got := Askable(five); len(got) != 3 {
		t.Fatalf("five questions = %d askable, want 3 (only the first four positions count)", len(got))
	}
	if got := Askable(map[string]any{}); len(got) != 0 {
		t.Fatalf("no questions = %+v", got)
	}
}

func TestTheRequestIsOneNoulPerOptionWithMaskedState(t *testing.T) {
	q := AskedQuestion{
		Index:    1,
		Question: "結果寄給 someone@example.com 嗎？",
		Options:  []AskedOption{{Label: "內網", Description: "DB_PASSWORD=hunter2"}, {Label: "公網"}},
	}
	body := AskRequestBody("jev-1.13.0", "請走內網", []AskedQuestion{q})
	asked := body["questions"].(map[string]any)
	if len(asked) != 2 || asked["q2_a"] == nil || asked["q2_b"] == nil {
		t.Fatalf("keys = %v", asked)
	}
	state := body["state"].(map[string]any)
	if state["user_prompt"] != "請走內網" || len(state) != 2 {
		t.Fatalf("state = %v", state)
	}
	raw := string(mustJSON(t, body))
	if strings.Contains(raw, "someone@example.com") || strings.Contains(raw, "hunter2") {
		t.Fatalf("unmasked: %s", raw)
	}
	instr := asked["q2_b"].(map[string]any)["instructions"].(map[string]any)["question"].(string)
	if !strings.Contains(instr, "`q2`") || !strings.Contains(instr, "`b`") || strings.Contains(instr, "公網") {
		t.Fatalf("instruction = %s", instr)
	}
}

func TestThePromptKeepsTheMaskedTail(t *testing.T) {
	long := strings.Repeat("舊", 3000) + "\nAuthorization: Bearer abc.def.ghi\n最後的指示：選內網"
	got := promptTail(long)
	if n := len([]rune(got)); n != askPromptChars || !strings.HasSuffix(got, "最後的指示：選內網") || strings.Contains(got, "abc.def.ghi") {
		t.Fatalf("tail = %d runes, %q", n, got)
	}
	if promptTail("  短的  ") != "短的" || promptTail("   ") != "" {
		t.Fatal("short prompts")
	}
}

func TestAMissingOrOutOfRangeAnswerSpoilsTheWholeResponse(t *testing.T) {
	q := AskedQuestion{Index: 0, Question: "q", Options: []AskedOption{{Label: "a"}, {Label: "b"}}}
	ok := `{"answers":{"q1_a":{"noul":0.9},"q1_b":{"noul":0.1}}}`
	a, err := parseAskAnswer([]byte(ok), []AskedQuestion{q})
	if err != nil || len(a.scores) != 1 || a.scores[0][0] != 0.9 || a.scores[0][1] != 0.1 {
		t.Fatalf("ok answer = %+v, %v", a, err)
	}
	for _, bad := range []string{
		`{"answers":{"q1_a":{"noul":0.9}}}`,
		`{"answers":{"q1_a":{"noul":1.2},"q1_b":{"noul":0.1}}}`,
		`{"answers":{"q1_a":{"noul":-0.1},"q1_b":{"noul":0.1}}}`,
		`{"answers":{"q1_a":{"noul":"high"},"q1_b":{"noul":0.1}}}`,
		`{}`,
	} {
		if _, err := parseAskAnswer([]byte(bad), []AskedQuestion{q}); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
}

func seedAskRun(t *testing.T, store *db.CoreStore, turn string) {
	t.Helper()
	seedProject(t, store, "P1", "agents-manager")
	seedBot(t, store, "bot-ask", "P1", "ask", "claude", "", "")
	seedRun(t, store, "run-ask", "bot-ask", "running", "idle", "pane-ask", "")
	seedQueuedTurn(t, store, turn, "bot-ask")
	mustExec(t, store, "UPDATE turns SET status = 'in_flight', run_id = 'run-ask', prompt_text = '選內網' WHERE id = ?", turn)
}

func TestAnAnswerThatFavoursOneOptionLandsOnceAndIsHandedBack(t *testing.T) {
	llm := &scriptedLLM{reply: func(map[string]any) ([]byte, error) {
		return []byte(`{"model":"jev-1.13.0","answers":{"q1_a":{"noul":0.9},"q1_b":{"noul":0.2}},"usage":{"input_tokens":88}}`), nil
	}}
	svc, store, _ := newRig(t, llm)
	seedAskRun(t, store, "turn-ask")
	deps := &askDeps{fakeDeps: &fakeDeps{keyReady: true}, pending: true}
	cfg := cfgFor(true, "P1")
	input := askInput(map[string]any{"question": "選哪個？", "options": []any{map[string]any{"label": "內網"}, map[string]any{"label": "公網"}}})

	cur, err := svc.currentPrompt(context.Background(), "bot-ask", "run-ask")
	if err != nil || cur == nil {
		t.Fatalf("current prompt = %+v, %v", cur, err)
	}
	ok, err := svc.AskContext(context.Background(), cfg, deps, "bot-ask", "run-ask", "tu-1", input, cur)
	if err != nil || !ok {
		t.Fatalf("ask = %v, %v; want true", ok, err)
	}
	if llm.count() != 1 {
		t.Fatalf("jev calls = %d, want 1", llm.count())
	}
	if len(deps.events) != 1 || deps.events[0] != AskEvent {
		t.Fatalf("events = %v", deps.events)
	}
	hint := svc.HintFor(context.Background(), cfg, deps, nil, db.Bot{ID: "bot-ask", ProjectID: "P1", Kind: "claude"}, "run-ask", "tu-1", input, true)
	if hint == nil {
		t.Fatal("hint = nil")
	}
	if hint["suggested_by"] != SuggestedBy || hint["suggestion_only"] != true {
		t.Fatalf("hint marks = %v", hint)
	}
	questions := hint["questions"].([]any)
	first := questions[0].(map[string]any)
	if first["suggested"] != json.Number("0") {
		t.Fatalf("suggested = %v, want option 0", first["suggested"])
	}
	again, err := svc.LookupAsk(context.Background(), "run-ask", "tu-1")
	if err != nil || again.Kind != AskHint {
		t.Fatalf("lookup = %+v, %v", again, err)
	}
	if llm.count() != 1 {
		t.Fatalf("a second look re-asked: calls = %d", llm.count())
	}
}

func TestAFailedAskIsOneErrorRowAndNeverRetried(t *testing.T) {
	llm := &scriptedLLM{reply: func(map[string]any) ([]byte, error) { return nil, errors.New("http 500") }}
	svc, store, _ := newRig(t, llm)
	seedAskRun(t, store, "turn-fail")
	deps := &askDeps{fakeDeps: &fakeDeps{keyReady: true}, pending: true}
	input := askInput(map[string]any{"question": "選？", "options": []any{map[string]any{"label": "a"}, map[string]any{"label": "b"}}})
	cur, _ := svc.currentPrompt(context.Background(), "bot-ask", "run-ask")
	if ok, err := svc.AskContext(context.Background(), cfgFor(true, "P1"), deps, "bot-ask", "run-ask", "tu-f", input, cur); err != nil || ok {
		t.Fatalf("ask = %v, %v; want false", ok, err)
	}
	pending, err := svc.LookupAsk(context.Background(), "run-ask", "tu-f")
	if err != nil || pending.Kind != AskNoHint {
		t.Fatalf("lookup = %+v, %v; want NoHint", pending, err)
	}
	if ok, _ := svc.AskContext(context.Background(), cfgFor(true, "P1"), deps, "bot-ask", "run-ask", "tu-f", input, cur); ok || llm.count() != 1 {
		t.Fatalf("retried: calls = %d", llm.count())
	}
}
