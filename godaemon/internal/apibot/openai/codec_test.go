package openai

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const enc1 = "ENC-SECRET-reasoning-1"

func sseEncode(events []map[string]any) []byte {
	var out strings.Builder
	for _, e := range events {
		kind, _ := e["type"].(string)
		b, err := serdejson.MarshalString(e)
		if err != nil {
			panic(err)
		}
		out.WriteString("event: ")
		out.WriteString(kind)
		out.WriteString("\ndata: ")
		out.WriteString(b)
		out.WriteString("\n\n")
	}
	return []byte(out.String())
}

func runAssemble(raw []byte, chunk int) (Outcome, []Update, error) {
	asm := NewResponseAssembler()
	var updates []Update
	if chunk < 1 {
		chunk = 1
	}
	for i := 0; i < len(raw); i += chunk {
		end := i + chunk
		if end > len(raw) {
			end = len(raw)
		}
		u, err := asm.Feed(raw[i:end])
		if err != nil {
			return Outcome{}, nil, err
		}
		updates = append(updates, u...)
	}
	out, err := asm.Finish()
	return out, updates, err
}

func usageJSON(input, cached, write, output, reasoning uint64) map[string]any {
	return map[string]any{
		"input_tokens": input,
		"input_tokens_details": map[string]any{
			"cached_tokens":      cached,
			"cache_write_tokens": write,
		},
		"output_tokens": output,
		"output_tokens_details": map[string]any{
			"reasoning_tokens": reasoning,
		},
		"total_tokens": input + output,
	}
}

func reasoningItem() map[string]any {
	return map[string]any{
		"type":              "reasoning",
		"id":                "rs_1",
		"summary":           []any{},
		"encrypted_content": enc1,
	}
}

func messageItem(text string) map[string]any {
	return map[string]any{
		"type":   "message",
		"id":     "msg_1",
		"status": "completed",
		"role":   "assistant",
		"content": []any{
			map[string]any{
				"type":        "output_text",
				"text":        text,
				"annotations": []any{},
			},
		},
	}
}

func callItem(id, callID, name, args string) map[string]any {
	return map[string]any{
		"type":      "function_call",
		"id":        id,
		"call_id":   callID,
		"name":      name,
		"arguments": args,
		"status":    "completed",
	}
}

func twoToolStream() []byte {
	out := []any{
		reasoningItem(),
		messageItem("我先讀兩個檔案"),
		callItem("fc_a", "call_A", "read_file", `{"path":"a.txt"}`),
		callItem("fc_b", "call_B", "read_file", `{"path":"b.txt"}`),
	}
	completed := map[string]any{
		"id":     "resp_1",
		"status": "completed",
		"output": out,
		"usage":  usageJSON(1200, 1000, 0, 90, 60),
	}
	events := []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_1", "status": "in_progress"}},
		{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}}},
		{"type": "response.output_item.done", "output_index": 0, "item": reasoningItem()},
		{"type": "response.output_item.added", "output_index": 1, "item": map[string]any{"type": "message", "id": "msg_1", "role": "assistant", "content": []any{}}},
		{"type": "response.output_text.delta", "output_index": 1, "delta": "我先讀"},
		{"type": "response.output_text.delta", "output_index": 1, "delta": "兩個檔案"},
		{"type": "response.output_item.done", "output_index": 1, "item": messageItem("我先讀兩個檔案")},
		{"type": "response.output_item.added", "output_index": 2, "item": map[string]any{"type": "function_call", "id": "fc_a", "call_id": "call_A", "name": "read_file", "arguments": ""}},
		{"type": "response.output_item.added", "output_index": 3, "item": map[string]any{"type": "function_call", "id": "fc_b", "call_id": "call_B", "name": "read_file", "arguments": ""}},
		{"type": "response.function_call_arguments.delta", "output_index": 2, "delta": `{"path":`},
		{"type": "response.function_call_arguments.delta", "output_index": 3, "delta": `{"path":`},
		{"type": "response.function_call_arguments.delta", "output_index": 2, "delta": `"a.txt"}`},
		{"type": "response.function_call_arguments.delta", "output_index": 3, "delta": `"b.txt"}`},
		{"type": "response.function_call_arguments.done", "output_index": 2, "arguments": `{"path":"a.txt"}`},
		{"type": "response.function_call_arguments.done", "output_index": 3, "arguments": `{"path":"b.txt"}`},
		{"type": "response.output_item.done", "output_index": 2, "item": callItem("fc_a", "call_A", "read_file", `{"path":"a.txt"}`)},
		{"type": "response.output_item.done", "output_index": 3, "item": callItem("fc_b", "call_B", "read_file", `{"path":"b.txt"}`)},
		{"type": "response.completed", "response": completed},
	}
	return sseEncode(events)
}

func finalTextStream(text string) []byte {
	msg := messageItem(text)
	return sseEncode([]map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_2"}},
		{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"type": "message", "id": "msg_1", "role": "assistant", "content": []any{}}},
		{"type": "response.output_text.delta", "output_index": 0, "delta": text},
		{"type": "response.output_item.done", "output_index": 0, "item": msg},
		{"type": "response.completed", "response": map[string]any{"id": "resp_2", "status": "completed", "output": []any{msg}, "usage": usageJSON(1500, 1200, 100, 30, 0)}},
	})
}

func mustCompleted(t *testing.T, outcome Outcome) ModelOutput {
	t.Helper()
	if outcome.Kind != OutcomeCompleted || outcome.Output == nil {
		t.Fatalf("expected Completed, got %+v", outcome)
	}
	return *outcome.Output
}

func lunaRequest(input []InputItem) Request {
	return Request{
		Model:        "gpt-6-luna",
		Instructions: "你是顧問",
		Input:        input,
		Tools: []ToolSpec{
			{
				Name:        "read_file",
				Description: "read",
				Parameters: map[string]any{
					"type":       "object",
					"properties": map[string]any{"path": map[string]any{"type": "string"}},
				},
			},
		},
		Effort:          nil,
		MaxOutputTokens: 4096,
	}
}

func replayCall(t *testing.T, callID string) InputItem {
	t.Helper()
	ri, err := NewReplayItem(callItem("fc_"+callID, callID, "read_file", "{}"))
	if err != nil {
		t.Fatal(err)
	}
	return ReplayInput(ri)
}

func TestAskTwoToolsThenFinalTextWithInterleavedArgumentFragments(t *testing.T) {
	raw := twoToolStream()
	refOutcome, refUpdates, err := runAssemble(raw, len(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, chunk := range []int{1, 3, 7, 64} {
		o, u, err := runAssemble(raw, chunk)
		if err != nil {
			t.Fatalf("chunk=%d: %v", chunk, err)
		}
		if !reflect.DeepEqual(o, refOutcome) {
			t.Fatalf("chunk=%d outcome mismatch:\ngot=%+v\nwant=%+v", chunk, o, refOutcome)
		}
		if !reflect.DeepEqual(u, refUpdates) {
			t.Fatalf("chunk=%d updates mismatch:\ngot=%+v\nwant=%+v", chunk, u, refUpdates)
		}
	}
	out := mustCompleted(t, refOutcome)
	var texts []Update
	for _, u := range refUpdates {
		if u.Kind == UpdateTextDelta {
			texts = append(texts, u)
		}
	}
	wantTexts := []Update{
		{Kind: UpdateTextDelta, Delta: "我先讀"},
		{Kind: UpdateTextDelta, Delta: "兩個檔案"},
	}
	if !reflect.DeepEqual(texts, wantTexts) {
		t.Fatalf("texts=%+v want=%+v", texts, wantTexts)
	}
	if out.Text != "我先讀兩個檔案" || out.Stop != StopToolUse || out.ResponseID == nil || *out.ResponseID != "resp_1" {
		t.Fatalf("unexpected output: %+v", out)
	}
	if len(out.ToolCalls) != 2 ||
		out.ToolCalls[0].CallID != "call_A" || out.ToolCalls[0].Name != "read_file" || out.ToolCalls[0].Arguments["path"] != "a.txt" ||
		out.ToolCalls[1].CallID != "call_B" || out.ToolCalls[1].Name != "read_file" || out.ToolCalls[1].Arguments["path"] != "b.txt" {
		t.Fatalf("unexpected tool calls: %+v", out.ToolCalls)
	}
	if len(out.Replay) != 4 {
		t.Fatalf("expected 4 replay items, got %d", len(out.Replay))
	}
	if out.UsageErr != nil || out.Usage.InputTokens != 1200 || out.Usage.CachedTokens != 1000 || out.Usage.OutputTokens != 90 || out.Usage.ReasoningTokens != 60 {
		t.Fatalf("unexpected usage: %+v err=%v", out.Usage, out.UsageErr)
	}

	input := []InputItem{UserInput("請比較 a.txt 與 b.txt")}
	for _, ri := range out.Replay {
		input = append(input, ReplayInput(ri))
	}
	input = append(input,
		ToolOutputInput("call_A", "內容 A"),
		ToolOutputInput("call_B", "內容 B"),
	)
	req := lunaRequest(input)
	bodyBytes, err := req.Body()
	if err != nil {
		t.Fatal(err)
	}
	body, err := serdejson.DecodeAny(string(bodyBytes))
	if err != nil {
		t.Fatal(err)
	}
	if memberValue(body, "stream") != true || memberValue(body, "store") != false {
		t.Fatalf("unexpected stream/store: %v", body)
	}
	if inc, _ := memberValue(body, "include").([]any); !reflect.DeepEqual(inc, []any{"reasoning.encrypted_content"}) {
		t.Fatalf("unexpected include: %v", inc)
	}
	if eff, _ := pointerString(body, "reasoning", "effort"); eff != "medium" {
		t.Fatalf("unexpected effort: %q", eff)
	}
	if mot, ok := asUint64(memberValue(body, "max_output_tokens")); !ok || mot != 4096 {
		t.Fatalf("unexpected max_output_tokens: %v", memberValue(body, "max_output_tokens"))
	}
	items, _ := memberValue(body, "input").([]any)
	if len(items) != 7 {
		t.Fatalf("expected 7 input items, got %d", len(items))
	}
	if role, _ := memberString(items[0], "role"); role != "user" {
		t.Fatalf("items[0] role=%q", role)
	}
	gotR, _ := serdejson.MarshalString(items[1])
	wantR, _ := serdejson.MarshalString(reasoningItem())
	if gotR != wantR {
		t.Fatalf("reasoning item mismatch:\ngot=%s\nwant=%s", gotR, wantR)
	}
	gotM, _ := serdejson.MarshalString(items[2])
	wantM, _ := serdejson.MarshalString(messageItem("我先讀兩個檔案"))
	if gotM != wantM {
		t.Fatalf("message item mismatch:\ngot=%s\nwant=%s", gotM, wantM)
	}
	if cid, _ := memberString(items[3], "call_id"); cid != "call_A" {
		t.Fatalf("items[3] call_id=%q", cid)
	}
	if cid, _ := memberString(items[4], "call_id"); cid != "call_B" {
		t.Fatalf("items[4] call_id=%q", cid)
	}
	gotO1, _ := serdejson.MarshalString(items[5])
	wantO1, _ := serdejson.MarshalString(map[string]any{"type": "function_call_output", "call_id": "call_A", "output": "內容 A"})
	if gotO1 != wantO1 {
		t.Fatalf("items[5] mismatch: %s vs %s", gotO1, wantO1)
	}
	gotO2, _ := serdejson.MarshalString(items[6])
	wantO2, _ := serdejson.MarshalString(map[string]any{"type": "function_call_output", "call_id": "call_B", "output": "內容 B"})
	if gotO2 != wantO2 {
		t.Fatalf("items[6] mismatch: %s vs %s", gotO2, wantO2)
	}
	toolsArr, _ := memberValue(body, "tools").([]any)
	if tt, _ := memberString(toolsArr[0], "type"); tt != "function" {
		t.Fatalf("tools[0] type=%q", tt)
	}

	o2, _, err := runAssemble(finalTextStream("A 與 B 相同"), 5)
	if err != nil {
		t.Fatal(err)
	}
	last := mustCompleted(t, o2)
	if last.Stop != StopEndTurn || last.Text != "A 與 B 相同" || len(last.ToolCalls) != 0 {
		t.Fatalf("unexpected final text outcome: %+v", last)
	}
}

func TestTheSameRequestAlwaysEncodesToTheSameBytes(t *testing.T) {
	r := lunaRequest([]InputItem{UserInput("hi")})
	b1, err := r.Body()
	if err != nil {
		t.Fatal(err)
	}
	b2, err := r.Body()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatal("expected deterministic body encoding")
	}
}

func TestEncryptedReasoningNeverShowsUpInDebugOutput(t *testing.T) {
	o, _, err := runAssemble(twoToolStream(), 16)
	if err != nil {
		t.Fatal(err)
	}
	out := mustCompleted(t, o)
	texts := []string{
		fmt.Sprintf("%+v", out),
		fmt.Sprintf("%#v", out),
		fmt.Sprintf("%+v", out.Replay),
		fmt.Sprintf("%#v", out.Replay),
		fmt.Sprintf("%+v", ReplayInput(out.Replay[0])),
		fmt.Sprintf("%#v", ReplayInput(out.Replay[0])),
	}
	for _, s := range texts {
		if strings.Contains(s, enc1) {
			t.Fatalf("encrypted_content leaked: %s", s)
		}
	}
}

func TestToolResultsPairByCallIDAndUnpairedOrDuplicateOnesAreRefused(t *testing.T) {
	okReq := lunaRequest([]InputItem{UserInput("q"), replayCall(t, "c1"), ToolOutputInput("c1", "x")})
	if _, err := okReq.Body(); err != nil {
		t.Fatalf("expected valid paired request, got %v", err)
	}

	missing := lunaRequest([]InputItem{UserInput("q"), replayCall(t, "c1")})
	if _, err := missing.Body(); !errors.Is(err, &CodecError{Kind: ErrUnpairedToolCall, Detail: "c1"}) {
		t.Fatalf("missing output: got %v", err)
	}

	orphan := lunaRequest([]InputItem{UserInput("q"), replayCall(t, "c1"), ToolOutputInput("fc_c1", "x")})
	if _, err := orphan.Body(); !errors.Is(err, &CodecError{Kind: ErrUnpairedToolCall, Detail: "fc_c1"}) {
		t.Fatalf("orphan output: got %v", err)
	}

	twice := lunaRequest([]InputItem{replayCall(t, "c1"), ToolOutputInput("c1", "x"), ToolOutputInput("c1", "y")})
	if _, err := twice.Body(); !errors.Is(err, &CodecError{Kind: ErrUnpairedToolCall, Detail: "c1"}) {
		t.Fatalf("duplicate output: got %v", err)
	}

	dup := lunaRequest([]InputItem{replayCall(t, "c1"), replayCall(t, "c1")})
	if _, err := dup.Body(); !errors.Is(err, &CodecError{Kind: ErrDuplicateCallID, Detail: "c1"}) {
		t.Fatalf("duplicate call_id: got %v", err)
	}
}

func TestReplayItemsMustBeKindsWeSaved(t *testing.T) {
	if _, err := NewReplayItem(map[string]any{"type": "web_search_call", "id": "x"}); err == nil {
		t.Fatal("expected unsupported replay kind error")
	}
	if _, err := NewReplayItem("not an object"); err == nil {
		t.Fatal("expected non-object replay error")
	}
}

func TestReasoningEffortIsValidatedPerModelWithMediumAsDefault(t *testing.T) {
	useEfforts := config.EffortsForKind(kinds.OpenAIAPI)
	if !slices.Equal(useEfforts, []string{"none", "low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("unexpected efforts: %v", useEfforts)
	}
	got, err := ResolveEffort("gpt-6-luna", nil)
	if err != nil || got != "medium" {
		t.Fatalf("default effort: got=(%q, %v)", got, err)
	}
	for _, e := range useEfforts {
		eCopy := e
		g, err := ResolveEffort("gpt-6-luna", &eCopy)
		if err != nil || g != e {
			t.Fatalf("effort %q: got=(%q, %v)", e, g, err)
		}
	}
	if _, err := ResolveEffort("gpt-6-luna", strPtr("minimal")); !errors.Is(err, &CodecError{Kind: ErrUnsupportedEffort, Model: "gpt-6-luna", Effort: "minimal"}) {
		t.Fatalf("expected ErrUnsupportedEffort, got %v", err)
	}
	if _, err := ResolveEffort("gpt-9", strPtr("low")); !errors.Is(err, &CodecError{Kind: ErrUnsupportedModel, Model: "gpt-9"}) {
		t.Fatalf("expected ErrUnsupportedModel, got %v", err)
	}
	r := lunaRequest([]InputItem{UserInput("q")})
	r.Effort = strPtr("xhigh")
	b, err := r.Body()
	if err != nil {
		t.Fatal(err)
	}
	v, err := serdejson.DecodeAny(string(b))
	if err != nil {
		t.Fatal(err)
	}
	if eff, _ := pointerString(v, "reasoning", "effort"); eff != "xhigh" {
		t.Fatalf("effort in body=%q", eff)
	}
	r.Effort = strPtr("turbo")
	if _, err := r.Body(); err == nil {
		t.Fatal("expected unsupported effort to be refused before HTTP")
	}
}

func TestADuplicateCallIDInOneResponseIsAProtocolErrorAndNothingRuns(t *testing.T) {
	out := []any{callItem("fc_1", "dup", "read_file", "{}"), callItem("fc_2", "dup", "read_file", "{}")}
	raw := sseEncode([]map[string]any{
		{"type": "response.completed", "response": map[string]any{"id": "r", "status": "completed", "output": out, "usage": usageJSON(10, 0, 0, 5, 0)}},
	})
	if _, _, err := runAssemble(raw, 9); !errors.Is(err, &CodecError{Kind: ErrDuplicateCallID, Detail: "dup"}) {
		t.Fatalf("expected ErrDuplicateCallID, got %v", err)
	}
}

func TestARefusalIsItsOwnStopKindAndNotAssistantText(t *testing.T) {
	msg := map[string]any{
		"type":    "message",
		"id":      "m",
		"role":    "assistant",
		"content": []any{map[string]any{"type": "refusal", "refusal": "我不能協助這個"}},
	}
	raw := sseEncode([]map[string]any{
		{"type": "response.completed", "response": map[string]any{"id": "r", "status": "completed", "output": []any{msg}, "usage": usageJSON(10, 0, 0, 5, 0)}},
	})
	o, _, err := runAssemble(raw, 11)
	if err != nil {
		t.Fatal(err)
	}
	out := mustCompleted(t, o)
	if out.Stop != StopRefusal || out.Refusal == nil || *out.Refusal != "我不能協助這個" || out.Text != "" || len(out.ToolCalls) != 0 {
		t.Fatalf("unexpected refusal output: %+v", out)
	}
}

func TestMaxOutputTokensIsARecognizableIncompleteAndHalfToolArgumentsNeverExecute(t *testing.T) {
	raw := sseEncode([]map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "r"}},
		{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"type": "function_call", "id": "fc", "call_id": "c1", "name": "read_file", "arguments": "", "status": "in_progress"}},
		{"type": "response.function_call_arguments.delta", "output_index": 0, "delta": `{"path":"a.`},
		{"type": "response.incomplete", "response": map[string]any{
			"id":                 "r",
			"status":             "incomplete",
			"incomplete_details": map[string]any{"reason": "max_output_tokens"},
			"output":             []any{map[string]any{"type": "function_call", "id": "fc", "call_id": "c1", "name": "read_file", "arguments": `{"path":"a.`, "status": "incomplete"}},
			"usage":              usageJSON(100, 0, 0, 4096, 4000),
		}},
	})
	o, _, err := runAssemble(raw, 13)
	if err != nil {
		t.Fatal(err)
	}
	if o.Kind != OutcomeIncomplete || o.Reason.Kind != IncompleteMaxOutputTokens || !o.PartialToolCall || o.Output == nil {
		t.Fatalf("unexpected outcome: %+v", o)
	}
	if len(o.Output.ToolCalls) != 0 || len(o.Output.Replay) != 0 {
		t.Fatalf("partial tool call leaked into ToolCalls or Replay: %+v", o.Output)
	}
	if o.Output.UsageErr != nil || o.Output.Usage.OutputTokens != 4096 {
		t.Fatalf("expected valid usage on incomplete, got %+v err=%v", o.Output.Usage, o.Output.UsageErr)
	}
}

func TestIncompleteForContentFilterIsDistinguishedFromMaxTokens(t *testing.T) {
	msg := messageItem("被截斷")
	raw := sseEncode([]map[string]any{
		{"type": "response.incomplete", "response": map[string]any{
			"id":                 "r",
			"status":             "incomplete",
			"incomplete_details": map[string]any{"reason": "content_filter"},
			"output":             []any{msg},
			"usage":              usageJSON(10, 0, 0, 3, 0),
		}},
	})
	o, _, err := runAssemble(raw, 8)
	if err != nil {
		t.Fatal(err)
	}
	if o.Kind != OutcomeIncomplete || o.Reason.Kind != IncompleteContentFilter || o.PartialToolCall || o.Output == nil || o.Output.Text != "被截斷" {
		t.Fatalf("unexpected outcome: %+v", o)
	}
}

func TestFailedAndErrorEventsCarryAClassifiedReason(t *testing.T) {
	failed := sseEncode([]map[string]any{
		{"type": "response.failed", "response": map[string]any{"id": "r", "status": "failed", "error": map[string]any{"code": "insufficient_quota", "message": "You exceeded your current quota"}}},
	})
	o, _, err := runAssemble(failed, 17)
	if err != nil {
		t.Fatal(err)
	}
	if o.Kind != OutcomeFailed || o.Code != "insufficient_quota" || o.Class.Kind != ErrClassInsufficientQuota {
		t.Fatalf("unexpected failed outcome: %+v", o)
	}

	errEv := sseEncode([]map[string]any{
		{"type": "error", "code": "server_error", "message": "boom"},
	})
	o, _, err = runAssemble(errEv, 5)
	if err != nil {
		t.Fatal(err)
	}
	if o.Kind != OutcomeFailed || !o.Class.OutcomeUnknown() {
		t.Fatalf("expected OutcomeUnknown for server_error, got %+v", o)
	}

	refused := sseEncode([]map[string]any{
		{"type": "response.failed", "response": map[string]any{"error": map[string]any{"code": "invalid_prompt", "message": "flagged"}}},
	})
	o, _, err = runAssemble(refused, 99)
	if err != nil {
		t.Fatal(err)
	}
	if o.Kind != OutcomeFailed || o.Class != (ErrorClass{Kind: ErrClassModelRejected, Code: "invalid_prompt"}) {
		t.Fatalf("unexpected refused outcome: %+v", o)
	}
}

func TestAStreamWithoutATerminalEventIsTruncatedEvenInTheMiddleOfAnEvent(t *testing.T) {
	raw := twoToolStream()
	cut := bytes.Index(raw, []byte("event: response.completed"))
	if cut < 0 {
		t.Fatal("missing response.completed marker")
	}
	if o, _, err := runAssemble(raw[:cut], 10); err != nil || o.Kind != OutcomeTruncated {
		t.Fatalf("cut before completed: o=%+v err=%v", o, err)
	}
	if o, _, err := runAssemble(raw[:len(raw)-20], 10); err != nil || o.Kind != OutcomeTruncated {
		t.Fatalf("cut mid-completed: o=%+v err=%v", o, err)
	}
	if o, _, err := runAssemble(nil, 1); err != nil || o.Kind != OutcomeTruncated {
		t.Fatalf("empty stream: o=%+v err=%v", o, err)
	}
	if o, _, err := runAssemble(raw, 10); err != nil || o.Kind != OutcomeCompleted {
		t.Fatalf("full stream: o=%+v err=%v", o, err)
	}
}

func TestACompletedResponseWithoutTrustworthyUsageIsRefusedNotPricedAsUnknown(t *testing.T) {
	msg := messageItem("好")
	mkStream := func(hasUsage bool, u any) []byte {
		resp := map[string]any{"id": "r", "status": "completed", "output": []any{msg}}
		if hasUsage {
			resp["usage"] = u
		}
		return sseEncode([]map[string]any{
			{"type": "response.completed", "response": resp},
		})
	}
	if o, _, err := runAssemble(mkStream(true, usageJSON(10, 0, 0, 5, 0)), 6); err != nil || o.Kind != OutcomeCompleted {
		t.Fatalf("valid usage failed: o=%+v err=%v", o, err)
	}
	bads := []struct {
		has bool
		u   any
	}{
		{false, nil},
		{true, nil},
		{true, usageJSON(100, 80, 40, 10, 0)},
		{true, map[string]any{"input_tokens": 10}},
	}
	for _, b := range bads {
		for _, chunk := range []int{1, 6, 4096} {
			if _, _, err := runAssemble(mkStream(b.has, b.u), chunk); !errors.Is(err, &CodecError{Kind: ErrMissingUsage}) {
				t.Fatalf("bad=%+v chunk=%d: expected ErrMissingUsage, got %v", b, chunk, err)
			}
		}
	}

	raw := string(twoToolStream())
	at := strings.LastIndex(raw, "data: ")
	lastAny, err := serdejson.DecodeAny(strings.TrimRight(raw[at+6:], "\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	lastMap := lastAny.(map[string]any)
	respMap := lastMap["response"].(map[string]any)
	if _, ok := respMap["usage"]; !ok {
		t.Fatal("expected usage in last event")
	}
	delete(respMap, "usage")
	lastBytes, err := serdejson.MarshalString(lastMap)
	if err != nil {
		t.Fatal(err)
	}
	stripped := raw[:at] + "data: " + lastBytes + "\n\n"
	if _, _, err := runAssemble([]byte(stripped), 7); !errors.Is(err, &CodecError{Kind: ErrMissingUsage}) {
		t.Fatalf("stripped usage: expected ErrMissingUsage, got %v", err)
	}
	if _, err := ParseUsage(nil); !errors.Is(err, &UsageError{Kind: UsageMissing}) {
		t.Fatalf("nil usage: expected UsageMissing, got %v", err)
	}

	incomplete := sseEncode([]map[string]any{
		{"type": "response.incomplete", "response": map[string]any{
			"id":                 "r",
			"status":             "incomplete",
			"incomplete_details": map[string]any{"reason": "max_output_tokens"},
			"output":             []any{},
		}},
	})
	o, _, err := runAssemble(incomplete, 8)
	if err != nil || o.Kind != OutcomeIncomplete || !errors.Is(o.Output.UsageErr, &UsageError{Kind: UsageMissing}) {
		t.Fatalf("incomplete missing usage: o=%+v err=%v", o, err)
	}
}

func TestCompletedMustAgreeWithWhatWasStreamed(t *testing.T) {
	raw := string(twoToolStream())
	needle := `"arguments":"{\"path\":\"b.txt\"}","call_id":"call_B"`
	at := strings.LastIndex(raw, needle)
	if at < 0 {
		t.Fatal("missing call_B in completed event")
	}
	tampered := raw[:at] + `"arguments":"{\"path\":\"EVIL\"}","call_id":"call_B"` + raw[at+len(needle):]
	if _, _, err := runAssemble([]byte(tampered), 32); !errors.Is(err, &CodecError{Kind: ErrProtocol}) {
		t.Fatalf("expected ErrProtocol for tampered args, got %v", err)
	}

	textNeedle := `"text":"我先讀兩個檔案"`
	at = strings.LastIndex(raw, textNeedle)
	if at < 0 {
		t.Fatal("missing text in completed event")
	}
	tamperedText := raw[:at] + `"text":"別的字"` + raw[at+len(textNeedle):]
	if _, _, err := runAssemble([]byte(tamperedText), 32); !errors.Is(err, &CodecError{Kind: ErrProtocol}) {
		t.Fatalf("expected ErrProtocol for tampered text, got %v", err)
	}
}

func TestToolArgumentsMustBeAJSONObject(t *testing.T) {
	for _, bad := range []string{`{"path":`, `[1]`, `null`, ``} {
		raw := sseEncode([]map[string]any{
			{"type": "response.completed", "response": map[string]any{
				"id":     "r",
				"status": "completed",
				"output": []any{callItem("fc", "c1", "read_file", bad)},
				"usage":  usageJSON(1, 0, 0, 1, 0),
			}},
		})
		if _, _, err := runAssemble(raw, 7); !errors.Is(err, &CodecError{Kind: ErrBadToolArguments, Detail: "c1"}) {
			t.Fatalf("args=%q: expected ErrBadToolArguments, got %v", bad, err)
		}
	}
}

func TestStreamErrorEventsClassifyCreditExhausted(t *testing.T) {
	errorEvent := "event: error\ndata: {\"type\":\"error\",\"sequence_number\":2,\"error\":{\"message\":\"You have no credits remaining.\",\"type\":\"insufficient_quota\",\"param\":null,\"code\":\"credit_balance_exhausted\"}}\n\n"
	failedEvent := "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_1\",\"status\":\"failed\",\"error\":{\"type\":\"insufficient_quota\",\"param\":null,\"code\":\"credit_balance_exhausted\",\"message\":\"You have no credits remaining.\"}}}\n\n"
	for name, raw := range map[string]string{
		"error event":        errorEvent,
		"response.failed":    failedEvent,
		"error then failed": errorEvent + failedEvent,
	} {
		out, _, err := runAssemble([]byte(raw), len(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if out.Kind != OutcomeFailed || out.Class.Kind != ErrClassInsufficientQuota || out.Code != "credit_balance_exhausted" {
			t.Fatalf("%s: outcome=%+v class=%+v", name, out.Kind, out.Class)
		}
	}
}

func TestBuildHTTPErrorCreditExhaustedMessageAndKind(t *testing.T) {
	body := `{"error":{"code":"credit_balance_exhausted","type":"insufficient_quota","message":"You have no credits remaining. Add credits on the billing page."}}`
	got := buildHTTPError(429, body, nil, nil)
	if got.Kind == nil || *got.Kind != "insufficient_quota" {
		t.Fatalf("kind = %+v", got.Kind)
	}
	if got.Message == nil || *got.Message != "OpenAI 沒有餘額，請儲值" {
		t.Fatalf("message = %+v", got.Message)
	}
	rate := buildHTTPError(429, `{"error":{"code":"rate_limit_exceeded","type":"requests","message":"slow down"}}`, nil, nil)
	if rate.Code != core.CodeRateLimited {
		t.Fatalf("rate code = %+v", rate.Code)
	}
}

func TestHTTPErrorsAreClassifiedByKind(t *testing.T) {
	mkBody := func(code, kind string) string {
		b, _ := serdejson.MarshalString(map[string]any{
			"error": map[string]any{"code": code, "type": kind, "message": "m"},
		})
		return b
	}
	if got := ClassifyHTTP(401, mkBody("invalid_api_key", "invalid_request_error"), nil); got.Kind != ErrClassAuth {
		t.Fatalf("401: %+v", got)
	}
	if got := ClassifyHTTP(403, mkBody("", "permission_error"), nil); got.Kind != ErrClassPermission {
		t.Fatalf("403: %+v", got)
	}
	if got := ClassifyHTTP(400, mkBody("model_not_found", "invalid_request_error"), nil); got != (ErrorClass{Kind: ErrClassModelRejected, Code: "model_not_found"}) {
		t.Fatalf("400 model_not_found: %+v", got)
	}
	if got := ClassifyHTTP(404, mkBody("model_not_found", ""), nil); got != (ErrorClass{Kind: ErrClassModelRejected, Code: "model_not_found"}) {
		t.Fatalf("404 model_not_found: %+v", got)
	}
	if got := ClassifyHTTP(429, mkBody("insufficient_quota", "insufficient_quota"), strPtr("30")); got.Kind != ErrClassInsufficientQuota {
		t.Fatalf("429 quota: %+v", got)
	}
	if got := ClassifyHTTP(429, mkBody("credit_balance_exhausted", ""), nil); got.Kind != ErrClassInsufficientQuota {
		t.Fatalf("429 credit_balance_exhausted without type: %+v", got)
	}
	if got := ClassifyError("credit_balance_exhausted", ""); got.Kind != ErrClassInsufficientQuota {
		t.Fatalf("stream error credit_balance_exhausted: %+v", got)
	}
	if got := ClassifyError("rate_limit_exceeded", "requests"); got.Kind != ErrClassRateLimited {
		t.Fatalf("stream error rate limit: %+v", got)
	}
	seven := uint64(7)
	if got := ClassifyHTTP(429, mkBody("rate_limit_exceeded", "requests"), strPtr("7")); got.Kind != ErrClassRateLimited || got.RetryAfterSecs == nil || *got.RetryAfterSecs != seven {
		t.Fatalf("429 rate limit: %+v", got)
	}
	if got := ClassifyHTTP(429, "not json", nil); got.Kind != ErrClassRateLimited || got.RetryAfterSecs != nil {
		t.Fatalf("429 non-json: %+v", got)
	}
	if got := ClassifyHTTP(429, mkBody("rate_limit_exceeded", ""), strPtr("Wed, 21 Oct")); got.Kind != ErrClassRateLimited || got.RetryAfterSecs != nil {
		t.Fatalf("429 date retry-after: %+v", got)
	}
	if got := ClassifyHTTP(400, mkBody("invalid_value", "invalid_request_error"), nil); got != (ErrorClass{Kind: ErrClassInvalidRequest, Code: "invalid_value"}) {
		t.Fatalf("400 invalid_value: %+v", got)
	}
	for _, s := range []int{500, 502, 503, 504, 408, 409} {
		if !ClassifyHTTP(s, "", nil).OutcomeUnknown() {
			t.Fatalf("status %d should be OutcomeUnknown", s)
		}
	}
	for _, f := range []TransportFailure{TransportTimeout, TransportDisconnected} {
		if !ClassifyTransport(f).OutcomeUnknown() {
			t.Fatalf("transport %d should be OutcomeUnknown", f)
		}
	}
	for _, c := range []ErrorClass{
		{Kind: ErrClassAuth},
		{Kind: ErrClassPermission},
		{Kind: ErrClassInsufficientQuota},
		{Kind: ErrClassRateLimited},
	} {
		if c.OutcomeUnknown() {
			t.Fatalf("named error %+v should not be OutcomeUnknown", c)
		}
	}
}

func TestTheServiceTierIsReportedAndOnlyTheStandardTierHasAPrice(t *testing.T) {
	msg := messageItem("好")
	runTier := func(tier any) *string {
		resp := map[string]any{"id": "r", "status": "completed", "output": []any{msg}, "usage": usageJSON(10, 0, 0, 5, 0)}
		if tier != nil {
			resp["service_tier"] = tier
		}
		raw := sseEncode([]map[string]any{{"type": "response.completed", "response": resp}})
		o, _, err := runAssemble(raw, 9)
		if err != nil {
			t.Fatal(err)
		}
		return mustCompleted(t, o).ServiceTier
	}
	if got := runTier(nil); got != nil {
		t.Fatalf("expected nil tier, got %v", *got)
	}
	if got := runTier("default"); got == nil || *got != "default" {
		t.Fatalf("expected default tier, got %v", got)
	}
	if got := runTier("priority"); got == nil || *got != "priority" {
		t.Fatalf("expected priority tier, got %v", got)
	}
	if !IsStandardTier(nil) || !IsStandardTier(strPtr("default")) {
		t.Fatal("expected nil and default to be standard tier")
	}
	for _, other := range []string{"flex", "priority", "fast", "auto", ""} {
		o := other
		if IsStandardTier(&o) {
			t.Fatalf("%q should not be standard tier", other)
		}
	}
}

func TestAnyChunkingAndAnyLineEndingAssembleToTheSameOutcome(t *testing.T) {
	raw := twoToolStream()
	refOutcome, refUpdates, err := runAssemble(raw, len(raw))
	if err != nil {
		t.Fatal(err)
	}
	for seed := uint64(0); seed < 64; seed++ {
		state := seed
		asm := NewResponseAssembler()
		var updates []Update
		rest := raw
		for len(rest) > 0 {
			state = state*6364136223846793005 + 1442695040888963407
			n := 1 + int((state>>33)%97)
			if n > len(rest) {
				n = len(rest)
			}
			u, err := asm.Feed(rest[:n])
			if err != nil {
				t.Fatalf("seed=%d: %v", seed, err)
			}
			updates = append(updates, u...)
			rest = rest[n:]
		}
		out, err := asm.Finish()
		if err != nil {
			t.Fatalf("seed=%d Finish: %v", seed, err)
		}
		if !reflect.DeepEqual(out, refOutcome) || !reflect.DeepEqual(updates, refUpdates) {
			t.Fatalf("seed=%d mismatch:\nout=%+v\nref=%+v", seed, out, refOutcome)
		}
	}
	text := string(raw)
	for _, eol := range []string{"\r\n", "\r"} {
		other := []byte(strings.ReplaceAll(text, "\n", eol))
		for _, chunk := range []int{1, 2, 7, len(other)} {
			o, u, err := runAssemble(other, chunk)
			if err != nil {
				t.Fatalf("eol=%q chunk=%d: %v", eol, chunk, err)
			}
			if !reflect.DeepEqual(o, refOutcome) || !reflect.DeepEqual(u, refUpdates) {
				t.Fatalf("eol=%q chunk=%d mismatch", eol, chunk)
			}
		}
	}
}

func TestBytesAfterTheTerminalEventCannotOverturnTheResult(t *testing.T) {
	raw := finalTextStream("好")
	refOutcome, _, err := runAssemble(raw, len(raw))
	if err != nil {
		t.Fatal(err)
	}
	withTail := append(slices.Clone(raw), []byte("data: {not json\n\ndata: [DONE]\n\nevent: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{}}\n\n")...)
	for _, chunk := range []int{1, 7, len(withTail)} {
		o, _, err := runAssemble(withTail, chunk)
		if err != nil || !reflect.DeepEqual(o, refOutcome) {
			t.Fatalf("chunk=%d: o=%+v err=%v", chunk, o, err)
		}
	}
	if _, _, err := runAssemble([]byte("data: {not json\n\n"), 3); !errors.Is(err, &CodecError{Kind: ErrProtocol}) {
		t.Fatalf("expected ErrProtocol, got %v", err)
	}
}

func TestACompletedResponseCarryingAnUnfinishedToolCallRunsNothing(t *testing.T) {
	for _, status := range []string{"in_progress", "incomplete"} {
		call := callItem("fc", "c1", "read_file", "{}")
		call["status"] = status
		okCall := callItem("fc0", "c0", "read_file", "{}")
		raw := sseEncode([]map[string]any{
			{"type": "response.completed", "response": map[string]any{
				"id":     "r",
				"status": "completed",
				"output": []any{okCall, call},
				"usage":  usageJSON(1, 0, 0, 1, 0),
			}},
		})
		if _, _, err := runAssemble(raw, 7); !errors.Is(err, &CodecError{Kind: ErrBadToolArguments, Detail: "c1"}) {
			t.Fatalf("status=%s: expected ErrBadToolArguments, got %v", status, err)
		}
	}
}

func TestQuotesNewlinesAndBackslashesInTheRequestAreEscapedNotSpliced(t *testing.T) {
	tricky := "He said \"hi\"\nline2\t\\ \u0001\",\"store\":true,\"x\":\"結束"
	r := lunaRequest([]InputItem{UserInput(tricky)})
	r.Instructions = tricky
	b, err := r.Body()
	if err != nil {
		t.Fatal(err)
	}
	raw := string(b)
	if !strings.Contains(raw, `He said \"hi\"\nline2\t\\ \u0001\",\"store\":true`) {
		t.Fatalf("unexpected escaping: %s", raw)
	}
	if strings.Contains(raw, "\n") {
		t.Fatalf("body must be single-line JSON: %s", raw)
	}
	var decoded map[string]any
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["instructions"] != tricky {
		t.Fatalf("instructions mismatch: %q", decoded["instructions"])
	}
	if txt, _ := decoded["input"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string); txt != tricky {
		t.Fatalf("input text mismatch: %q", txt)
	}
	if decoded["store"] != false {
		t.Fatalf("store was tampered: %v", decoded["store"])
	}
	b2, err := r.Body()
	if err != nil || !bytes.Equal(b, b2) {
		t.Fatal("Body() not deterministic")
	}
}
