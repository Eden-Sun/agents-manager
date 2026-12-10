package codexasync

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

type obj = map[string]any

func ask(callID string, questions any) string {
	return mustJSON(obj{"type": "response_item", "payload": obj{"type": "function_call", "name": askTool, "call_id": callID,
		"arguments": mustJSON(obj{"questions": questions})}})
}

func reply(callID string, index int, answer string) string {
	items := mustJSON([]any{obj{"answer": answer, "question": "q", "questionItemId": mustJSON([]any{askTool, callID, index})}})
	return mustJSON(obj{"type": "response_item", "payload": obj{"type": "message", "role": "user",
		"content": []any{obj{"type": "input_text", "text": replyTag + "\n" + items + "\n" + replyClose}}}})
}

func titles(qs ...string) []any {
	out := make([]any, len(qs))
	for i, q := range qs {
		out[i] = obj{"title": q}
	}
	return out
}

func q(call, title string) AsyncQuestion {
	return AsyncQuestion{CallID: call, Title: title, Options: []string{}}
}

func collapsed(chat string, count int) (AsyncScreen, string) {
	return AsyncScreen{Count: count}, fmt.Sprintf("%s\n• Queued follow-up inputs\n  ? %d question · 7s\n    shift+← to answer\n› Ask Codex to do anything\n", chat, count)
}

func head(s string, n int) string {
	return strings.Join(rustLines(s)[:n], "\n")
}

const staleTurns = `{"timestamp":"2026-10-22T07:58:00.782Z","type":"session_meta","payload":{"cli_version":"0.163.0","source":"cli"}}
{"timestamp":"2026-10-22T07:58:00.782Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1"}}
{"timestamp":"2026-10-22T07:58:01.261Z","type":"turn_context","payload":{"turn_id":"turn-1"}}
{"timestamp":"2026-10-22T07:58:03.975Z","type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"call-1","arguments":"{\"questions\":[{\"title\":\"測試題：要選哪個顏色？\",\"options\":[\"紅色\",\"藍色\"]}]}"}}
{"timestamp":"2026-10-22T08:00:09.193Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1"}}
{"timestamp":"2026-10-22T08:01:57.146Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-2"}}
{"timestamp":"2026-10-22T08:01:57.160Z","type":"turn_context","payload":{"turn_id":"turn-2"}}
{"timestamp":"2026-10-22T08:02:00.057Z","type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"call-2","arguments":"{\"questions\":[{\"title\":\"測試題：要選哪個顏色？\",\"options\":[\"紅色\",\"藍色\"]}]}"}}
{"timestamp":"2026-10-22T08:05:05.193Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-2"}}
{"timestamp":"2026-10-22T08:05:43.976Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-3"}}
{"timestamp":"2026-10-22T08:05:43.988Z","type":"turn_context","payload":{"turn_id":"turn-3"}}
{"timestamp":"2026-10-22T08:05:46.211Z","type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"call-3","arguments":"{\"questions\":[{\"title\":\"測試題二：要選哪個水果？\",\"options\":[\"蘋果\",\"香蕉\"]}]}"}}
{"timestamp":"2026-10-22T08:09:50.480Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-3"}}
{"timestamp":"2026-10-22T12:37:00.472Z","type":"event_msg","payload":{"type":"thread_settings_applied"}}
{"timestamp":"2026-10-22T12:37:05.354Z","type":"event_msg","payload":{"type":"thread_settings_applied"}}
{"timestamp":"2026-10-22T12:37:05.360Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-4"}}
{"timestamp":"2026-10-22T12:37:05.649Z","type":"turn_context","payload":{"turn_id":"turn-4"}}
{"timestamp":"2026-10-22T12:37:08.534Z","type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"call-4","arguments":"{\"questions\":[{\"title\":\"實測題：要選哪個城市？\",\"options\":[\"台北\",\"高雄\"]}]}"}}
`

func TestCompletedOldTurnsDoNotHideTheCurrentQuestion(t *testing.T) {
	pending := PendingAsyncQuestions(staleTurns)
	want := []AsyncQuestion{{CallID: "call-4", Title: "實測題：要選哪個城市？", Options: []string{"台北", "高雄"}}}
	if !reflect.DeepEqual(pending, want) {
		t.Fatalf("%#v", pending)
	}
	s, text := collapsed("", 1)
	if len(Resolve(pending, s, text)) != 1 {
		t.Fatal("resolve")
	}
}

func TestResumedHistoryKeepsEndedQuestionsClearedWithoutANewSessionMarker(t *testing.T) {
	before := head(staleTurns, 17)
	if strings.Count(before, "session_meta") != 1 || len(PendingAsyncQuestions(before)) != 0 {
		t.Fatal("before")
	}
	if PendingAsyncQuestions(staleTurns)[0].CallID != "call-4" {
		t.Fatal("call-4")
	}
	finished := staleTurns + mustJSON(obj{"type": "event_msg", "payload": obj{"type": "task_complete", "turn_id": "turn-4"}})
	if len(PendingAsyncQuestions(finished)) != 0 {
		t.Fatal("finished")
	}
}

func TestCompletionAndInterruptionClearUnansweredQuestions(t *testing.T) {
	for _, kind := range []string{"task_complete", "turn_aborted"} {
		log := ask("old", titles("Old?")) + "\n" + mustJSON(obj{"type": "event_msg", "payload": obj{"type": kind, "turn_id": "old-turn"}})
		if len(PendingAsyncQuestions(log)) != 0 {
			t.Fatal(kind)
		}
		log += "\n" + ask("new", titles("New?"))
		if got := PendingAsyncQuestions(log); !reflect.DeepEqual(got, []AsyncQuestion{q("new", "New?")}) {
			t.Fatal(kind, got)
		}
	}
}

func TestAnsweringOneQuestionKeepsTheOtherInTheCurrentTurn(t *testing.T) {
	log := strings.Join([]string{
		mustJSON(obj{"type": "event_msg", "payload": obj{"type": "task_started", "turn_id": "current"}}),
		ask("current", titles("First?", "Second?")),
		mustJSON(obj{"type": "turn_context", "payload": obj{"turn_id": "current"}}),
		reply("current", 0, "answer"),
	}, "\n")
	pending := PendingAsyncQuestions(log)
	if len(pending) != 1 || pending[0].CallID != "current" || pending[0].Index != 1 || pending[0].Title != "Second?" {
		t.Fatal(pending)
	}
	s, text := collapsed("", 1)
	if len(Resolve(pending, s, text)) != 1 {
		t.Fatal("resolve")
	}
}

func TestACutFirstBoundaryLineIsIgnoredAndAnUnprovenBoundaryDoesNotClearQuestions(t *testing.T) {
	for _, kind := range []string{"task_complete", "turn_aborted"} {
		boundary := mustJSON(obj{"type": "event_msg", "payload": obj{"type": kind}})
		cut := boundary[1:]
		current := ask("new", titles("New?"))
		if got := PendingAsyncQuestions(cut + "\n" + current); !reflect.DeepEqual(got, []AsyncQuestion{q("new", "New?")}) {
			t.Fatal(kind, got)
		}
		pending := PendingAsyncQuestions(ask("old", titles("Old?")) + "\n" + cut + "\n" + current)
		if len(pending) != 2 {
			t.Fatal(kind, pending)
		}
		s, text := collapsed("", 1)
		if len(Resolve(pending, s, text)) != 0 {
			t.Fatal(kind)
		}
	}
}

func TestQuotedOrNestedTerminalEventsAreNotBoundaries(t *testing.T) {
	terminal := obj{"type": "event_msg", "payload": obj{"type": "task_complete"}}
	log := strings.Join([]string{
		ask("old", titles("Old?")),
		mustJSON(obj{"type": "response_item", "payload": obj{"type": "function_call_output", "output": mustJSON(terminal)}}),
		mustJSON(obj{"type": "event_msg", "payload": obj{"type": "item_completed", "item": terminal}}),
		mustJSON(obj{"type": "turn_context", "payload": obj{"type": "turn_aborted"}}),
	}, "\n")
	if got := PendingAsyncQuestions(log); !reflect.DeepEqual(got, []AsyncQuestion{q("old", "Old?")}) {
		t.Fatal(got)
	}
}

func TestClearingACompletedTurnDoesNotGuessPastACurrentTurnSkip(t *testing.T) {
	log := head(staleTurns, 13) + "\n" + ask("current", titles("Skipped?", "Still pending?"))
	pending := PendingAsyncQuestions(log)
	if len(pending) != 2 {
		t.Fatal(pending)
	}
	s, text := collapsed("", 1)
	if len(Resolve(pending, s, text)) != 0 {
		t.Fatal("不取最後 N 題，當前回合 skip 歧義仍降級")
	}
}

func TestAnUnansweredQuestionIsReadFromTheRollout(t *testing.T) {
	log := "{cut first line\n" + ask("c1", []any{obj{"title": "Which color?", "options": []any{"red", "blue", "green"}}})
	want := []AsyncQuestion{{CallID: "c1", Title: "Which color?", Options: []string{"red", "blue", "green"}}}
	if got := PendingAsyncQuestions(log); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestAFreeTextQuestionHasNoOptions(t *testing.T) {
	got := PendingAsyncQuestions(ask("c1", []any{obj{"title": "你的名字？"}, obj{"title": "地址？", "options": nil}}))
	if len(got) != 2 || len(got[0].Options) != 0 || len(got[1].Options) != 0 || got[1].Index != 1 {
		t.Fatal(got)
	}
}

func TestAReplyAnswersOnlyItsOwnQuestion(t *testing.T) {
	log := strings.Join([]string{
		ask("c1", []any{obj{"title": "Pick a size?", "options": []any{"S", "M"}}, obj{"title": "Your name?"}}),
		reply("other", 0, "x"),
		reply("c1", 0, "S"),
	}, "\n")
	got := PendingAsyncQuestions(log)
	if len(got) != 1 || got[0].CallID != "c1" || got[0].Index != 1 || got[0].Title != "Your name?" {
		t.Fatal(got)
	}
	if len(PendingAsyncQuestions(log+"\n"+reply("c1", 1, "Bob"))) != 0 {
		t.Fatal("answered")
	}
}

func TestEventCopiesAreIgnored(t *testing.T) {
	cp := mustJSON(obj{"type": "event_msg", "payload": obj{"type": "item_completed", "item": obj{"type": "AgentMessage", "id": "c1", "delivery": "async",
		"questions": []any{obj{"title": "Which color?", "options": []any{"red"}}}}}})
	log := strings.Join([]string{ask("c1", titles("Which color?")), cp, reply("c1", 0, "red"), cp}, "\n")
	if len(PendingAsyncQuestions(log)) != 0 {
		t.Fatal("copies")
	}
}

func TestAnOrdinaryUserMessageDoesNotAnswer(t *testing.T) {
	chat := mustJSON(obj{"type": "response_item", "payload": obj{"type": "message", "role": "user",
		"content": []any{obj{"type": "input_text", "text": "request_user_input_async 那題我晚點回"}}}})
	if len(PendingAsyncQuestions(ask("c1", titles("Q?"))+"\n"+chat)) != 1 {
		t.Fatal("chat")
	}
}

const collapsedScreen = `• Which color?
  • red
  • blue
  • green
• Working (39s • esc to interrupt)
• Queued follow-up inputs
  ? 1 question · 7s
    shift+← to answer
› Ask Codex to do anything
  GPT-6.1-Sol default · ~/proj · Ask for color choice
  ← for agents · ? for shortcuts
`

const expandedScreen = `• Working (44s • esc to interrupt)
• Queued follow-up inputs
  Which color?
  › 1. red
    2. blue
    3. green
    4. Other
  enter submit   ^] skip   shift+→ main prompt
`

const expandedOfTwo = `• Queued follow-up inputs
  1 of 2
  Pick a size?
  › 1. S
    2. M
    3. Other
  enter submit   ^] skip   shift+→ main prompt   shift+← next question
`

func screenEq(t *testing.T, text string, want AsyncScreen, ok bool) {
	t.Helper()
	got, gotOK := ScreenOf(text)
	if gotOK != ok || (ok && got != want) {
		t.Fatalf("%q: got %+v %v", text, got, gotOK)
	}
}

func TestTheScreenStateIsReadFromTheRealScreens(t *testing.T) {
	screenEq(t, collapsedScreen, AsyncScreen{Count: 1}, true)
	screenEq(t, expandedScreen, AsyncScreen{Expanded: true, Count: 1}, true)
	screenEq(t, expandedOfTwo, AsyncScreen{Expanded: true, Count: 2}, true)
	screenEq(t, strings.Replace(collapsedScreen, "? 1 question · 7s", "? 3 questions · 12s", 1), AsyncScreen{Count: 3}, true)
}

func TestSharedFrontendFixturesHaveTheSameAsyncScreenStates(t *testing.T) {
	const root = "../../../web/src/lib/__fixtures__/"
	raw, err := os.ReadFile(root + "codex-async-screen-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		File     string `json:"file"`
		Expected *struct {
			Expanded bool
			Count    int
		} `json:"expected"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range cases {
		text, err := os.ReadFile(root + c.File)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := ScreenOf(string(text))
		if c.Expected == nil {
			if ok {
				t.Errorf("%s: want none, got %+v", c.File, got)
			}
			continue
		}
		if !ok || got.Expanded != c.Expected.Expanded || got.Count != c.Expected.Count {
			t.Errorf("%s: got %+v %v want %+v", c.File, got, ok, *c.Expected)
		}
	}
}

func TestQuotedTextAndLookalikesAreNotThePrompt(t *testing.T) {
	for _, s := range []string{
		"• 使用者看到 `? 1 question` 和 shift+← to answer\n› Ask Codex to do anything\n",
		"  ? 1 question · 7s\n  something else\n",
		"  ? 0 questions\n  shift+← to answer\n",
		"  ? for shortcuts\n",
		"",
	} {
		screenEq(t, s, AsyncScreen{}, false)
	}
}

func TestAllPendingQuestionsAreTheOnesOnScreenWhenTheCountsAgree(t *testing.T) {
	s, text := collapsed("（原文已捲出畫面）", 2)
	if len(Resolve([]AsyncQuestion{q("a", "Q1?"), q("b", "Q2?")}, s, text)) != 2 {
		t.Fatal("agree")
	}
}

func TestASkippedNewQuestionIsNeverGuessed(t *testing.T) {
	s, text := collapsed("• Pick a size?\n  • S\n  Your name?", 1)
	if len(Resolve([]AsyncQuestion{q("a", "Pick a size?"), q("a2", "Your name?")}, s, text)) != 0 {
		t.Fatal("guessed")
	}
}

func TestAVisibleSkippedQuestionIsNotEvidenceForWhatIsPending(t *testing.T) {
	s, text := collapsed("• Q2?\n  • a\n  • b", 1)
	if len(Resolve([]AsyncQuestion{q("a", "Q1?"), q("b", "Q2?")}, s, text)) != 0 {
		t.Fatal("guessed")
	}
}

func callIDs(qs []AsyncQuestion) []string {
	out := []string{}
	for _, q := range qs {
		out = append(out, q.CallID)
	}
	return out
}

func TestAnOldSkippedQuestionDegradesTheCollapsedStateButNotTheExpandedPanel(t *testing.T) {
	s, text := collapsed("• 現在這題？\n  • 是", 1)
	both := []AsyncQuestion{q("old", "早先跳過的？"), q("new", "現在這題？")}
	if len(Resolve(both, s, text)) != 0 {
		t.Fatal("collapsed")
	}
	expanded := "• Queued follow-up inputs\n  現在這題？\n  Type your answer\n  enter submit   ^] skip   shift+→ main prompt\n"
	if got := callIDs(Resolve(both, AsyncScreen{Expanded: true, Count: 1}, expanded)); !reflect.DeepEqual(got, []string{"new"}) {
		t.Fatal(got)
	}
}

func TestFewerPendingThanOnScreenDegrades(t *testing.T) {
	s, text := collapsed("", 3)
	if len(Resolve([]AsyncQuestion{q("a", "Q?")}, s, text)) != 0 {
		t.Fatal("fewer")
	}
}

func TestATitleMustMatchInFullNotAsASubstring(t *testing.T) {
	panel := func(title string) string {
		return "• Queued follow-up inputs\n  " + title + "\n  Type your answer\n  enter submit   ^] skip   shift+→ main prompt\n"
	}
	s := AsyncScreen{Expanded: true, Count: 1}
	if len(Resolve([]AsyncQuestion{q("a", "Name?")}, s, panel("Full Name?"))) != 0 ||
		len(Resolve([]AsyncQuestion{q("a", "Full Name?")}, s, panel("Name?"))) != 0 {
		t.Fatal("substring")
	}
	if len(Resolve([]AsyncQuestion{q("a", "Full Name?")}, s, panel("1 of 2\n  Full Name?"))) != 1 {
		t.Fatal("頁碼行不是題目的一部分")
	}
	if !TitleIn("Full Name?", "• Full Name?\n  • a\n") || TitleIn("Name?", "• Full Name?\n  • a\n") || TitleIn("Full Name?", "• Name?\n") {
		t.Fatal("title_in")
	}
	if !TitleIn("這是很長的題目折成兩行？", "• 這是很長的題目\n  折成兩行？\n  • a\n") {
		t.Fatal("折行拼回來算")
	}
}

func TestAnExpandedPanelMatchesQuestionsByTheirText(t *testing.T) {
	text := "• Old question?\n• Queued follow-up inputs\n  Your name?\n  Type your answer\n  enter submit   ^] skip   shift+→ main prompt\n"
	s := AsyncScreen{Expanded: true, Count: 1}
	if got := callIDs(Resolve([]AsyncQuestion{q("a", "Old question?"), q("b", "Your name?")}, s, text)); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatal(got)
	}
	if len(Resolve([]AsyncQuestion{q("a", "Unrelated?")}, s, text)) != 0 {
		t.Fatal("unrelated")
	}
}

func TestTheReasonNamesTheQuestion(t *testing.T) {
	two := AsyncScreen{Count: 2}
	one := Snapshot{Screen: AsyncScreen{Count: 1}, Questions: []AsyncQuestion{q("c", "你說的\n選單是哪個？")}}
	if got := ReasonText(one); got != "codex 提問等你回答：你說的 選單是哪個？" {
		t.Fatal(got)
	}
	if got := ReasonText(Snapshot{Screen: two, Questions: []AsyncQuestion{q("c", "第一題？"), q("c", "第二題？")}}); got != "codex 提問等你回答（共 2 題）：第一題？" {
		t.Fatal(got)
	}
	if got := ReasonText(Snapshot{Screen: two, Questions: []AsyncQuestion{q("c", strings.Repeat("長", 120))}}); !strings.HasSuffix(got, "…") {
		t.Fatal(got)
	}
	if got := ReasonText(Snapshot{Screen: two}); got != "codex 有 2 題非同步提問等你回答（終端按 shift+← 展開）" {
		t.Fatal(got)
	}
}

func TestEdgeParsingMatchesRust(t *testing.T) {
	if n, ok := collapsedCount("? +2 questions"); !ok || n != 2 {
		t.Fatal("rust usize parse accepts a leading +")
	}
	for _, s := range []string{"? -2 questions", "? 2 questionsx", "? ++2 question", "?2question"} {
		if _, ok := collapsedCount(s); ok {
			t.Fatal(s)
		}
	}
	if _, ok := decode(`{"a":1} x`); ok {
		t.Fatal("trailing garbage")
	}
	if _, ok := decode("{\"a\":1} \n"); !ok {
		t.Fatal("trailing whitespace")
	}
	if _, ok := asU64(json.Number("1.0")); ok {
		t.Fatal("serde as_u64 rejects floats")
	}
}
