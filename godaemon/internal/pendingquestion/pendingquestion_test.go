package pendingquestion

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func ask(id, question string) string {
	b, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{
		"type": "tool_use", "id": id, "name": "AskUserQuestion",
		"input": map[string]any{"questions": []any{map[string]any{"question": question, "header": "連線方式", "multiSelect": false,
			"options": []any{map[string]any{"label": "內網 http (Recommended)", "description": "流量留在 VPC"}, map[string]any{"label": "公網 https", "description": "拿掉白名單"}}}}}}}}})
	return string(b)
}

func answer(id string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "User answered"}}}})
	return string(b)
}

func sidechain(e string) string {
	var v map[string]any
	_ = json.Unmarshal([]byte(e), &v)
	v["isSidechain"] = true
	b, _ := json.Marshal(v)
	return string(b)
}

func question(t *testing.T, got map[string]any) map[string]any {
	t.Helper()
	return got["questions"].([]any)[0].(map[string]any)
}

func lines(l ...string) string { return strings.Join(l, "\n") }

func TestAnUnansweredQuestionIsReadFromTheTranscript(t *testing.T) {
	got, ok := PendingAsk(lines("{broken first line cut by the tail read", ask("t1", "prod console 連 prod RPA 要走哪條路？")))
	if !ok {
		t.Fatal("有一題在等")
	}
	q := question(t, got)
	if q["question"] != "prod console 連 prod RPA 要走哪條路？" || q["options"].([]any)[1].(map[string]any)["label"] != "公網 https" {
		t.Fatalf("%v", q)
	}
}

func TestAnAnsweredQuestionIsNotPending(t *testing.T) {
	if _, ok := PendingAsk(lines(ask("t1", "舊題"), answer("t1"))); ok {
		t.Fatal("answered")
	}
	got, ok := PendingAsk(lines(ask("t1", "舊題"), answer("t1"), ask("t2", "新題")))
	if !ok || question(t, got)["question"] != "新題" {
		t.Fatalf("%v", got)
	}
}

func TestTheEntryCarriesTheToolUseID(t *testing.T) {
	id, input, ok := PendingAskEntry(lines(ask("t1", "舊題"), answer("t1"), ask("t2", "舊題")))
	if !ok || id != "t2" || question(t, input)["question"] != "舊題" {
		t.Fatal(id, input)
	}
}

func TestAResultForAnotherToolDoesNotAnswerTheQuestion(t *testing.T) {
	if _, ok := PendingAsk(lines(ask("t1", "還在等"), answer("other-tool"))); !ok {
		t.Fatal("still pending")
	}
}

func TestSidechainQuestionsDoNotReplaceOrAnswerMainlineQuestions(t *testing.T) {
	mainline := ask("main", "主線問題")
	got, ok := PendingAsk(lines(mainline, sidechain(ask("side", "旁支問題"))))
	if !ok || question(t, got)["question"] != "主線問題" {
		t.Fatal(got)
	}
	got, ok = PendingAsk(lines(mainline, sidechain(answer("main"))))
	if !ok || question(t, got)["question"] != "主線問題" {
		t.Fatal(got)
	}
}

func TestNothingToShowWithoutARealQuestion(t *testing.T) {
	if _, ok := PendingAsk(""); ok {
		t.Fatal("empty")
	}
	if _, ok := PendingAsk(`{"message":{"content":[{"type":"tool_use","id":"t1","name":"AskUserQuestion","input":{}}]}}`); ok {
		t.Fatal("bad input")
	}
}

func TestAPIRequestRecordsAfterTheQuestionDoNotHideOrAnswerIt(t *testing.T) {
	raw, err := os.ReadFile("../../../crates/am-lifecycle/src/lifecycle/fixtures/claude_2.1.300_api_request.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	apiLog := strings.TrimSuffix(string(raw), "\n")
	if !strings.Contains(apiLog, `"type":"api-request-shape"`) {
		t.Fatal("fixture shape")
	}
	blob := func(entry string) string {
		var v map[string]any
		_ = json.Unmarshal([]byte(entry), &v)
		b, _ := json.Marshal(map[string]any{"type": "api-request-blob", "hash": "h", "sessionId": "s", "message": v["message"]})
		return string(b)
	}
	all := []string{ask("t1", "還在等")}
	for range 4 {
		all = append(all, strings.Split(apiLog, "\n")...)
	}
	all = append(all, blob(answer("t1")), blob(ask("t9", "副本")))
	log := lines(all...)
	if len(log) >= TailBytes {
		t.Fatalf("實測一回合遠小於檔尾：%d", len(log))
	}
	id, input, ok := PendingAskEntry(log)
	if !ok || id != "t1" || question(t, input)["question"] != "還在等" {
		t.Fatal("題目還在等", id)
	}
	if _, ok := PendingAsk(lines(log, answer("t1"))); ok {
		t.Fatal("answered")
	}
}

func withNull(e string, set func(v map[string]any)) string {
	var v map[string]any
	_ = json.Unmarshal([]byte(e), &v)
	set(v)
	b, _ := json.Marshal(v)
	return string(b)
}

func TestANullFieldIsNotAString(t *testing.T) {
	nullType := withNull(ask("toolu_1", "要用哪個？"), func(v map[string]any) { v["type"] = nil })
	id, input, ok := PendingAskEntry(nullType)
	if !ok || id != "toolu_1" || question(t, input)["question"] != "要用哪個？" {
		t.Fatalf("a null outer type still reads the content: %q %v %v", id, input, ok)
	}
	noID := withNull(ask("", "缺 id"), func(v map[string]any) {
		v["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["id"] = nil
	})
	nullAnswer := withNull(answer(""), func(v map[string]any) {
		v["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["tool_use_id"] = nil
	})
	id, _, ok = PendingAskEntry(lines(noID, nullAnswer))
	if !ok || id != "" {
		t.Fatalf("a null tool_use_id does not answer a question without an id: %q %v", id, ok)
	}
}
