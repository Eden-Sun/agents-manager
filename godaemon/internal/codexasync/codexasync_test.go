package codexasync

import (
	"encoding/json"
	"os"
	"reflect"
	"strconv"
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

func ask(callID string, questions any) string {
	return mustJSON(map[string]any{"type": "response_item", "payload": map[string]any{"type": "function_call", "name": askTool, "call_id": callID,
		"arguments": mustJSON(map[string]any{"questions": questions})}})
}

func reply(callID string, index int, answer string) string {
	items := mustJSON([]any{map[string]any{"answer": answer, "question": "q", "questionItemId": mustJSON([]any{askTool, callID, index})}})
	return mustJSON(map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user",
		"content": []any{map[string]any{"type": "input_text", "text": replyTag + "\n" + items + "\n" + replyEnd}}}})
}

func event(kind string) string {
	return mustJSON(map[string]any{"type": "event_msg", "payload": map[string]any{"type": kind, "turn_id": "old-turn"}})
}

type obj2 = map[string]any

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

func q(call, title string) Question { return Question{CallID: call, Title: title, Options: []string{}} }

func collapsed(chat string, count int) (Screen, string) {
	return Screen{Count: count}, chat + "\n• Queued follow-up inputs\n  ? " + itoa(count) + " question · 7s\n    shift+← to answer\n› Ask Codex to do anything\n"
}

func itoa(n int) string { return strconv.Itoa(n) }

func firstLines(n int) string { return strings.Join(strings.Split(staleTurns, "\n")[:n], "\n") }

func TestCompletedOldTurnsDoNotHideTheCurrentQuestion(t *testing.T) {
	var meta obj2
	if err := json.Unmarshal([]byte(strings.Split(staleTurns, "\n")[0]), &meta); err != nil || meta["payload"].(obj2)["cli_version"] != "0.163.0" {
		t.Fatal(err)
	}
	pending := PendingQuestions(staleTurns)
	want := []Question{{CallID: "call-4", Index: 0, Title: "實測題：要選哪個城市？", Options: []string{"台北", "高雄"}}}
	if !reflect.DeepEqual(pending, want) {
		t.Fatalf("%+v", pending)
	}
	s, text := collapsed("", 1)
	if len(Resolve(pending, s, text)) != 1 {
		t.Fatal("resolve")
	}
}

func TestResumedHistoryKeepsEndedQuestionsClearedWithoutANewSessionMarker(t *testing.T) {
	before := firstLines(17)
	if strings.Count(before, "session_meta") != 1 || len(PendingQuestions(before)) != 0 {
		t.Fatal("before new question")
	}
	if PendingQuestions(staleTurns)[0].CallID != "call-4" {
		t.Fatal("call-4")
	}
	finished := staleTurns + mustJSON(obj2{"type": "event_msg", "payload": obj2{"type": "task_complete", "turn_id": "turn-4"}})
	if len(PendingQuestions(finished)) != 0 {
		t.Fatal("finished")
	}
}

func TestCompletionAndInterruptionClearUnansweredQuestions(t *testing.T) {
	for _, kind := range []string{"task_complete", "turn_aborted"} {
		log := ask("old", []any{obj2{"title": "Old?"}}) + "\n" + event(kind)
		if len(PendingQuestions(log)) != 0 {
			t.Fatal(kind)
		}
		log += "\n" + ask("new", []any{obj2{"title": "New?"}})
		if got := PendingQuestions(log); !reflect.DeepEqual(got, []Question{q("new", "New?")}) {
			t.Fatalf("%s: %+v", kind, got)
		}
	}
}

func TestAnsweringOneQuestionKeepsTheOtherInTheCurrentTurn(t *testing.T) {
	log := strings.Join([]string{
		mustJSON(obj2{"type": "event_msg", "payload": obj2{"type": "task_started", "turn_id": "current"}}),
		ask("current", []any{obj2{"title": "First?"}, obj2{"title": "Second?"}}),
		mustJSON(obj2{"type": "turn_context", "payload": obj2{"turn_id": "current"}}),
		reply("current", 0, "answer"),
	}, "\n")
	pending := PendingQuestions(log)
	if len(pending) != 1 || pending[0].CallID != "current" || pending[0].Index != 1 || pending[0].Title != "Second?" {
		t.Fatalf("%+v", pending)
	}
	s, text := collapsed("", 1)
	if len(Resolve(pending, s, text)) != 1 {
		t.Fatal("resolve")
	}
}

func TestACutFirstBoundaryLineIsIgnoredAndAnUnprovenBoundaryDoesNotClearQuestions(t *testing.T) {
	for _, kind := range []string{"task_complete", "turn_aborted"} {
		boundary := mustJSON(obj2{"type": "event_msg", "payload": obj2{"type": kind}})
		cut := boundary[1:]
		current := ask("new", []any{obj2{"title": "New?"}})
		if got := PendingQuestions(cut + "\n" + current); !reflect.DeepEqual(got, []Question{q("new", "New?")}) {
			t.Fatalf("%+v", got)
		}
		pending := PendingQuestions(ask("old", []any{obj2{"title": "Old?"}}) + "\n" + cut + "\n" + current)
		if len(pending) != 2 {
			t.Fatalf("%+v", pending)
		}
		s, text := collapsed("", 1)
		if len(Resolve(pending, s, text)) != 0 {
			t.Fatal("unproven boundary")
		}
	}
}

func TestQuotedOrNestedTerminalEventsAreNotBoundaries(t *testing.T) {
	terminal := obj2{"type": "event_msg", "payload": obj2{"type": "task_complete"}}
	log := strings.Join([]string{
		ask("old", []any{obj2{"title": "Old?"}}),
		mustJSON(obj2{"type": "response_item", "payload": obj2{"type": "function_call_output", "output": mustJSON(terminal)}}),
		mustJSON(obj2{"type": "event_msg", "payload": obj2{"type": "item_completed", "item": terminal}}),
		mustJSON(obj2{"type": "turn_context", "payload": obj2{"type": "turn_aborted"}}),
	}, "\n")
	if got := PendingQuestions(log); !reflect.DeepEqual(got, []Question{q("old", "Old?")}) {
		t.Fatalf("%+v", got)
	}
}

func TestClearingACompletedTurnDoesNotGuessPastACurrentTurnSkip(t *testing.T) {
	log := firstLines(13) + "\n" + ask("current", []any{obj2{"title": "Skipped?"}, obj2{"title": "Still pending?"}})
	pending := PendingQuestions(log)
	if len(pending) != 2 {
		t.Fatalf("%+v", pending)
	}
	s, text := collapsed("", 1)
	if len(Resolve(pending, s, text)) != 0 {
		t.Fatal("不取最後 N 題，當前回合 skip 歧義仍降級")
	}
}

func TestAnUnansweredQuestionIsReadFromTheRollout(t *testing.T) {
	log := "{cut first line\n" + ask("c1", []any{obj2{"title": "Which color?", "options": []any{"red", "blue", "green"}}})
	want := []Question{{CallID: "c1", Title: "Which color?", Options: []string{"red", "blue", "green"}}}
	if got := PendingQuestions(log); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestAFreeTextQuestionHasNoOptions(t *testing.T) {
	got := PendingQuestions(ask("c1", []any{obj2{"title": "你的名字？"}, obj2{"title": "地址？", "options": nil}}))
	if len(got) != 2 || len(got[0].Options) != 0 || len(got[1].Options) != 0 || got[1].Index != 1 {
		t.Fatalf("%+v", got)
	}
	got = PendingQuestions(ask("c2", []any{obj2{"title": "Pick?", "options": []any{obj2{"label": " A "}, obj2{"x": 1}, " ", 3}}}))
	if !reflect.DeepEqual(got[0].Options, []string{"A"}) {
		t.Fatalf("{label} 物件也收：%+v", got)
	}
}

func TestAReplyAnswersOnlyItsOwnQuestion(t *testing.T) {
	log := strings.Join([]string{
		ask("c1", []any{obj2{"title": "Pick a size?", "options": []any{"S", "M"}}, obj2{"title": "Your name?"}}),
		reply("other", 0, "x"),
		reply("c1", 0, "S"),
	}, "\n")
	got := PendingQuestions(log)
	if len(got) != 1 || got[0].CallID != "c1" || got[0].Index != 1 || got[0].Title != "Your name?" {
		t.Fatalf("%+v", got)
	}
	if len(PendingQuestions(log+"\n"+reply("c1", 1, "Bob"))) != 0 {
		t.Fatal("全部答完")
	}
}

func TestEventCopiesAreIgnored(t *testing.T) {
	cp := mustJSON(obj2{"type": "event_msg", "payload": obj2{"type": "item_completed", "item": obj2{"type": "AgentMessage", "id": "c1", "delivery": "async",
		"questions": []any{obj2{"title": "Which color?", "options": []any{"red"}}}}}})
	log := strings.Join([]string{ask("c1", []any{obj2{"title": "Which color?"}}), cp, reply("c1", 0, "red"), cp}, "\n")
	if len(PendingQuestions(log)) != 0 {
		t.Fatal("副本不算")
	}
}

func TestAnOrdinaryUserMessageDoesNotAnswer(t *testing.T) {
	chat := mustJSON(obj2{"type": "response_item", "payload": obj2{"type": "message", "role": "user",
		"content": []any{obj2{"type": "input_text", "text": "request_user_input_async 那題我晚點回"}}}})
	if len(PendingQuestions(ask("c1", []any{obj2{"title": "Q?"}})+"\n"+chat)) != 1 {
		t.Fatal("一般訊息不算回答")
	}
}

const collapsedScreen = "• Which color?\n  • red\n  • blue\n  • green\n• Working (39s • esc to interrupt)\n• Queued follow-up inputs\n  ? 1 question · 7s\n    shift+← to answer\n› Ask Codex to do anything\n  GPT-6.1-Sol default · ~/proj · Ask for color choice\n  ← for agents · ? for shortcuts\n"
const expandedScreen = "• Working (44s • esc to interrupt)\n• Queued follow-up inputs\n  Which color?\n  › 1. red\n    2. blue\n    3. green\n    4. Other\n  enter submit   ^] skip   shift+→ main prompt\n"
const expandedOfTwo = "• Queued follow-up inputs\n  1 of 2\n  Pick a size?\n  › 1. S\n    2. M\n    3. Other\n  enter submit   ^] skip   shift+→ main prompt   shift+← next question\n"

func screen(t *testing.T, text string) *Screen {
	t.Helper()
	s, ok := AsyncScreen(text)
	if !ok {
		return nil
	}
	return &s
}

func TestTheScreenStateIsReadFromTheRealScreens(t *testing.T) {
	cases := []struct {
		text string
		want Screen
	}{
		{collapsedScreen, Screen{Count: 1}},
		{expandedScreen, Screen{Expanded: true, Count: 1}},
		{expandedOfTwo, Screen{Expanded: true, Count: 2}},
		{strings.Replace(collapsedScreen, "? 1 question · 7s", "? 3 questions · 12s", 1), Screen{Count: 3}},
	}
	for i, c := range cases {
		if got := screen(t, c.text); got == nil || *got != c.want {
			t.Errorf("%d: %+v", i, got)
		}
	}
}

var sharedFixtures = map[string]string{
	"codex-0.163-async-collapsed.txt":                "../../../web/src/lib/__fixtures__/codex-0.163-async-collapsed.txt",
	"codex-0.163-async-expanded.txt":                 "../../../web/src/lib/__fixtures__/codex-0.163-async-expanded.txt",
	"codex-0.163-async-expanded-of2.txt":             "../../../web/src/lib/__fixtures__/codex-0.163-async-expanded-of2.txt",
	"codex-0.163-async-free-text.txt":                "../../../web/src/lib/__fixtures__/codex-0.163-async-free-text.txt",
	"codex-0.163-async-other-typed.txt":              "../../../web/src/lib/__fixtures__/codex-0.163-async-other-typed.txt",
	"codex-0.163.0-macos-collapsed.txt":              "../../../web/src/lib/__fixtures__/codex-0.163.0-macos-collapsed.txt",
	"codex-0.163.0-macos-expanded.txt":               "../../../web/src/lib/__fixtures__/codex-0.163.0-macos-expanded.txt",
	"codex-0.163.0-macos-expanded-of2-synthetic.txt": "../../../web/src/lib/__fixtures__/codex-0.163.0-macos-expanded-of2-synthetic.txt",
	"codex-async-quoted-hints.txt":                   "../../../web/src/lib/__fixtures__/codex-async-quoted-hints.txt",
	"codex-async-unrelated-footer.txt":               "../../../web/src/lib/__fixtures__/codex-async-unrelated-footer.txt",
	"codex-async-ordinary-menu.txt":                  "../../../web/src/lib/__fixtures__/codex-async-ordinary-menu.txt",
	"codex-async-control-hint-nonqueue.txt":          "../../../web/src/lib/__fixtures__/codex-async-control-hint-nonqueue.txt",
}

func TestSharedFrontendFixturesHaveTheSameAsyncScreenStates(t *testing.T) {
	raw, err := os.ReadFile("../../../web/src/lib/__fixtures__/codex-async-screen-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		File     string `json:"file"`
		Expected *struct {
			Expanded bool `json:"expanded"`
			Count    int  `json:"count"`
		} `json:"expected"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) != len(sharedFixtures) {
		t.Fatalf("cases = %d, fixtures = %d, %v", len(cases), len(sharedFixtures), err)
	}
	for _, c := range cases {
		path, ok := sharedFixtures[c.File]
		if !ok {
			t.Fatalf("新的共用 fixture %s 要加進 sharedFixtures", c.File)
		}
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got := screen(t, string(text))
		switch {
		case c.Expected == nil && got != nil:
			t.Errorf("%s: want none, got %+v", c.File, got)
		case c.Expected != nil && (got == nil || got.Expanded != c.Expected.Expanded || got.Count != c.Expected.Count):
			t.Errorf("%s: want %+v, got %+v", c.File, c.Expected, got)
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
		if got := screen(t, s); got != nil {
			t.Errorf("%q: %+v", s, got)
		}
	}
}

func TestAllPendingQuestionsAreTheOnesOnScreenWhenTheCountsAgree(t *testing.T) {
	s, text := collapsed("（原文已捲出畫面）", 2)
	if len(Resolve([]Question{q("a", "Q1?"), q("b", "Q2?")}, s, text)) != 2 {
		t.Fatal("題數一致就全認")
	}
}

func TestASkippedNewQuestionIsNeverGuessed(t *testing.T) {
	s, text := collapsed("• Pick a size?\n  • S\n  Your name?", 1)
	if len(Resolve([]Question{q("a", "Pick a size?"), q("a2", "Your name?")}, s, text)) != 0 {
		t.Fatal("跳過歧義要降級")
	}
}

func TestAVisibleSkippedQuestionIsNotEvidenceForWhatIsPending(t *testing.T) {
	s, text := collapsed("• Q2?\n  • a\n  • b", 1)
	if len(Resolve([]Question{q("a", "Q1?"), q("b", "Q2?")}, s, text)) != 0 {
		t.Fatal("看得到的跳過題不是證據")
	}
}

func TestAnOldSkippedQuestionDegradesTheCollapsedStateButNotTheExpandedPanel(t *testing.T) {
	s, text := collapsed("• 現在這題？\n  • 是", 1)
	two := []Question{q("old", "早先跳過的？"), q("new", "現在這題？")}
	if len(Resolve(two, s, text)) != 0 {
		t.Fatal("收合降級")
	}
	expanded := "• Queued follow-up inputs\n  現在這題？\n  Type your answer\n  enter submit   ^] skip   shift+→ main prompt\n"
	got := Resolve(two, Screen{Expanded: true, Count: 1}, expanded)
	if len(got) != 1 || got[0].CallID != "new" {
		t.Fatalf("%+v", got)
	}
}

func TestFewerPendingThanOnScreenDegrades(t *testing.T) {
	s, text := collapsed("", 3)
	if len(Resolve([]Question{q("a", "Q?")}, s, text)) != 0 {
		t.Fatal("少於畫面題數降級")
	}
}

func TestATitleMustMatchInFullNotAsASubstring(t *testing.T) {
	panel := func(title string) string {
		return "• Queued follow-up inputs\n  " + title + "\n  Type your answer\n  enter submit   ^] skip   shift+→ main prompt\n"
	}
	s := Screen{Expanded: true, Count: 1}
	if len(Resolve([]Question{q("a", "Name?")}, s, panel("Full Name?"))) != 0 || len(Resolve([]Question{q("a", "Full Name?")}, s, panel("Name?"))) != 0 {
		t.Fatal("子字串不算")
	}
	if len(Resolve([]Question{q("a", "Full Name?")}, s, panel("1 of 2\n  Full Name?"))) != 1 {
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
	s := Screen{Expanded: true, Count: 1}
	got := Resolve([]Question{q("a", "Old question?"), q("b", "Your name?")}, s, text)
	if len(got) != 1 || got[0].CallID != "b" {
		t.Fatalf("%+v", got)
	}
	if len(Resolve([]Question{q("a", "Unrelated?")}, s, text)) != 0 {
		t.Fatal("unrelated")
	}
}
