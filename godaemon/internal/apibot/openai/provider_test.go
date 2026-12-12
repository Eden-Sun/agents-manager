package openai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

type queuedReply struct {
	resp *http.Response
	err  error
}

type fakeHTTP struct {
	mu    sync.Mutex
	queue []queuedReply
	Port  *portstest.FakeAPIHTTP
}

func newFakeHTTP() *fakeHTTP {
	f := &fakeHTTP{}
	f.Port = &portstest.FakeAPIHTTP{
		Handle: func(*http.Request) (*http.Response, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.queue) == 0 {
				return nil, errors.New("unexpected HTTP call: queue empty")
			}
			next := f.queue[0]
			f.queue = f.queue[1:]
			return next.resp, next.err
		},
	}
	return f
}

func (f *fakeHTTP) enqueue(resp *http.Response, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, queuedReply{resp: resp, err: err})
}

func (f *fakeHTTP) enqueueBytes(status int, header http.Header, body []byte) {
	h := http.Header{}
	if header != nil {
		h = header.Clone()
	}
	f.enqueue(&http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(bytes.NewReader(body)),
	}, nil)
}

func apiErrorOf(t *testing.T, err error) *core.APIError {
	t.Helper()
	var ae *core.APIError
	if !errors.As(err, &ae) {
		t.Fatalf("expected *core.APIError, got %T (%v)", err, err)
	}
	return ae
}

func hasCompletedTool(st *core.State, id string) bool {
	_, ok := st.CompletedToolIDs[id]
	return ok
}

const (
	providerFakeKey = "sk-test-FAKE-not-a-real-key"
	providerEnc     = "ENC-SECRET-reasoning-blob"
	argsA           = `{"command":"ls"}`
	argsB           = `{"command":"view","path":"/work/a.txt"}`
)

func providerReasoningItem() map[string]any {
	return map[string]any{
		"type":              "reasoning",
		"id":                "rs_1",
		"summary":           []any{},
		"encrypted_content": providerEnc,
	}
}

func twoToolsStream(u map[string]any) []byte {
	out := []any{
		providerReasoningItem(),
		callItem("fc_a", "call_A", "bash", argsA),
		callItem("fc_b", "call_B", "str_replace_based_edit_tool", argsB),
	}
	return sseEncode([]map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_1", "status": "in_progress"}},
		{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}}},
		{"type": "response.output_item.done", "output_index": 0, "item": providerReasoningItem()},
		{"type": "response.output_item.added", "output_index": 1, "item": map[string]any{"type": "function_call", "id": "fc_a", "call_id": "call_A", "name": "bash", "arguments": ""}},
		{"type": "response.output_item.added", "output_index": 2, "item": map[string]any{"type": "function_call", "id": "fc_b", "call_id": "call_B", "name": "str_replace_based_edit_tool", "arguments": ""}},
		{"type": "response.function_call_arguments.delta", "output_index": 1, "delta": argsA[:9]},
		{"type": "response.function_call_arguments.delta", "output_index": 2, "delta": argsB[:14]},
		{"type": "response.function_call_arguments.delta", "output_index": 1, "delta": argsA[9:]},
		{"type": "response.function_call_arguments.delta", "output_index": 2, "delta": argsB[14:]},
		{"type": "response.function_call_arguments.done", "output_index": 1, "arguments": argsA},
		{"type": "response.function_call_arguments.done", "output_index": 2, "arguments": argsB},
		{"type": "response.output_item.done", "output_index": 1, "item": callItem("fc_a", "call_A", "bash", argsA)},
		{"type": "response.output_item.done", "output_index": 2, "item": callItem("fc_b", "call_B", "str_replace_based_edit_tool", argsB)},
		{"type": "response.completed", "response": map[string]any{"id": "resp_1", "status": "completed", "output": out, "usage": u}},
	})
}

func providerFinalTextStream(text string) []byte {
	msg := messageItem(text)
	return sseEncode([]map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_2"}},
		{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"type": "message", "id": "msg_1", "role": "assistant", "content": []any{}}},
		{"type": "response.output_text.delta", "output_index": 0, "delta": text},
		{"type": "response.output_item.done", "output_index": 0, "item": msg},
		{"type": "response.completed", "response": map[string]any{"id": "resp_2", "status": "completed", "output": []any{msg}, "usage": usageJSON(900, 300, 100, 30, 0)}},
	})
}

func lunaOptions() core.SessionOptions {
	return core.SessionOptions{
		Model:           "gpt-6-luna",
		Effort:          "medium",
		MaxOutputTokens: 4096,
	}
}

func mustLuna(t *testing.T, httpPort ports.APIHTTPPort) *OpenAiProvider {
	t.Helper()
	p, err := withStandardPricing(lunaOptions(), httpPort, portstest.NewFakeClock(1700000000000))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func testTransport(endpoint string) core.Transport {
	return core.Transport{
		Endpoint:         endpoint,
		Key:              providerFakeKey,
		Timeout:          5 * time.Second,
		MaxResponseBytes: 1024 * 1024,
	}
}

func freshState() *core.State {
	v := uint64(2)
	prov := ID
	return &core.State{
		Messages:         []core.Message{{Role: "user", Content: "list the workspace and show a.txt"}},
		Responses:        []core.Response{},
		CompletedToolIDs: make(map[string]struct{}),
		V:                &v,
		Provider:         &prov,
	}
}

func runTurnHarness(t *testing.T, provider *OpenAiProvider, endpoint string, state *core.State, maxCalls int) (core.StopReason, []core.ToolCall, [][]byte, []core.QuotedRequest, []string) {
	t.Helper()
	if state.CompletedToolIDs == nil {
		state.CompletedToolIDs = make(map[string]struct{})
	}
	var executed []core.ToolCall
	var sent [][]byte
	var encoded []core.QuotedRequest
	var snapshots []string
	snapshot := func() {
		raw, err := serdejson.MarshalString(state)
		if err != nil {
			t.Fatal(err)
		}
		snapshots = append(snapshots, raw)
	}
	codec := provider.Codec()
	for callIdx := 0; callIdx < maxCalls; callIdx++ {
		state.APIPending = true
		snapshot()

		req, err := provider.Encode(provider.Effort(), "You are a careful assistant.", state.Messages, nil)
		if err != nil {
			t.Fatalf("Encode: %v", err)
		}
		encoded = append(encoded, req)
		sent = append(sent, req.(*OpenAiRequest).Wire())

		resp, err := provider.Send(context.Background(), testTransport(endpoint), req, nil)
		if err != nil {
			t.Fatalf("Send: %v", err)
		}
		out, err := codec.Accept(state, resp)
		if err != nil {
			t.Fatalf("Accept: %v", err)
		}
		state.APIPending = false
		if len(out.Calls) > 0 {
			id := out.Calls[0].ID
			state.ToolPending = &id
		} else {
			state.ToolPending = nil
		}
		snapshot()

		if len(out.Calls) == 0 {
			return out.Stop, executed, sent, encoded, snapshots
		}
		var results []core.ToolResult
		for _, call := range out.Calls {
			id := call.ID
			state.ToolPending = &id
			snapshot()
			executed = append(executed, call)
			outText, isErr := "a.txt\nb.txt", false
			if call.ID == "call_B" {
				outText, isErr = "no such file", true
			}
			results = append(results, core.ToolResult{CallID: call.ID, Output: outText, IsError: isErr})
			state.CompletedToolIDs[call.ID] = struct{}{}
			codec.PutToolResults(state, results, nil, len(results) > 1)
			snapshot()
		}
		state.ToolPending = nil
		snapshot()
	}
	t.Fatalf("exceeded maxCalls=%d", maxCalls)
	return core.StopReason{}, nil, nil, nil, nil
}

func runFullTurn(t *testing.T) ([]any, [][]byte, *core.State, []string, []core.ToolCall) {
	t.Helper()
	client := newFakeHTTP()
	client.enqueueBytes(200, http.Header{"Content-Type": []string{"text/event-stream"}}, twoToolsStream(usageJSON(1200, 200, 100, 80, 30)))
	client.enqueueBytes(200, http.Header{"Content-Type": []string{"text/event-stream"}}, providerFinalTextStream("workspace has two files"))

	provider := mustLuna(t, client.Port)
	state := freshState()
	stop, executed, sent, _, snapshots := runTurnHarness(t, provider, OfficialEndpoint, state, 8)
	if stop.Kind != core.StopEndTurn {
		t.Fatalf("expected EndTurn, got %+v", stop)
	}
	reqs := client.Port.Seen()
	for _, r := range reqs {
		if r.Header.Get("Authorization") != "Bearer "+providerFakeKey {
			t.Fatalf("unexpected auth header: %q", r.Header.Get("Authorization"))
		}
	}
	if len(reqs) != len(sent) {
		t.Fatalf("reqs=%d sent=%d", len(reqs), len(sent))
	}
	var bodies []any
	for i, r := range reqs {
		if !bytes.Equal(r.Body, sent[i]) {
			t.Fatalf("wire mismatch at %d", i)
		}
		v, err := serdejson.DecodeAny(string(r.Body))
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, v)
	}
	return bodies, sent, state, snapshots, executed
}

func TestATurnWithTwoInterleavedToolCallsSendsTheResultsBackAndEndsWithText(t *testing.T) {
	bodies, _, state, _, executed := runFullTurn(t)
	if len(bodies) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(bodies))
	}
	if len(executed) != 2 || executed[0].ID != "call_A" || executed[0].Name != "bash" || executed[1].ID != "call_B" || executed[1].Name != "str_replace_based_edit_tool" {
		t.Fatalf("executed=%+v", executed)
	}
	if cmd, _ := memberString(executed[0].Input, "command"); cmd != "ls" {
		t.Fatalf("executed[0].Input=%v", executed[0].Input)
	}
	if cmd, _ := memberString(executed[1].Input, "command"); cmd != "view" {
		t.Fatalf("executed[1].Input=%v", executed[1].Input)
	}

	first := bodies[0]
	if memberValue(first, "store") != false || memberValue(first, "stream") != true || memberValue(first, "model") != "gpt-6-luna" {
		t.Fatalf("first=%v", first)
	}
	if inc, _ := memberValue(first, "include").([]any); !reflect.DeepEqual(inc, []any{"reasoning.encrypted_content"}) {
		t.Fatalf("include=%v", inc)
	}
	if eff, _ := pointerString(first, "reasoning", "effort"); eff != "medium" {
		t.Fatalf("effort=%q", eff)
	}
	if instr, _ := memberString(first, "instructions"); instr != "You are a careful assistant." {
		t.Fatalf("instructions=%q", instr)
	}
	toolsArr, _ := memberValue(first, "tools").([]any)
	var toolNames []string
	for _, tl := range toolsArr {
		n, _ := memberString(tl, "name")
		toolNames = append(toolNames, n)
	}
	if !slices.Equal(toolNames, []string{"bash", "str_replace_based_edit_tool"}) {
		t.Fatalf("toolNames=%v", toolNames)
	}
	if _, hasPrev := memberExists(first, "previous_response_id"); hasPrev {
		t.Fatal("unexpected previous_response_id")
	}

	input, _ := memberValue(bodies[1], "input").([]any)
	var types []string
	for _, item := range input {
		tp, _ := memberString(item, "type")
		types = append(types, tp)
	}
	if !slices.Equal(types, []string{"message", "reasoning", "function_call", "function_call", "function_call_output", "function_call_output"}) {
		t.Fatalf("input types=%v", types)
	}
	gotR, _ := serdejson.MarshalString(input[1])
	wantR, _ := serdejson.MarshalString(providerReasoningItem())
	if gotR != wantR {
		t.Fatalf("reasoning replay mismatch:\ngot=%s\nwant=%s", gotR, wantR)
	}
	if cid0, _ := memberString(input[2], "call_id"); cid0 != "call_A" {
		t.Fatalf("input[2] call_id=%q", cid0)
	}
	if cid1, _ := memberString(input[3], "call_id"); cid1 != "call_B" {
		t.Fatalf("input[3] call_id=%q", cid1)
	}
	gotOut1, _ := serdejson.MarshalString(input[4])
	wantOut1, _ := serdejson.MarshalString(map[string]any{"type": "function_call_output", "call_id": "call_A", "output": "a.txt\nb.txt"})
	if gotOut1 != wantOut1 {
		t.Fatalf("input[4]=%s want=%s", gotOut1, wantOut1)
	}
	gotOut2, _ := serdejson.MarshalString(input[5])
	wantOut2, _ := serdejson.MarshalString(map[string]any{"type": "function_call_output", "call_id": "call_B", "output": "no such file"})
	if gotOut2 != wantOut2 {
		t.Fatalf("input[5]=%s want=%s", gotOut2, wantOut2)
	}

	if len(state.Responses) != 2 {
		t.Fatalf("responses len=%d", len(state.Responses))
	}
	if vt := (OpenAiCodec{}).VisibleText(state.Responses[len(state.Responses)-1]); vt != "workspace has two files" {
		t.Fatalf("visible_text=%q", vt)
	}
	if !hasCompletedTool(state, "call_A") || !hasCompletedTool(state, "call_B") || state.ToolPending != nil || state.APIPending {
		t.Fatalf("unexpected final state: %s", state.String())
	}
}

func TestResumingFromACheckpointSendsTheSameBytesAsTheUninterruptedTurn(t *testing.T) {
	_, sent, finished, snapshots, _ := runFullTurn(t)
	var durable *core.State
	for i := len(snapshots) - 1; i >= 0; i-- {
		var st core.State
		if err := serdejson.UnmarshalString(snapshots[i], &st); err != nil {
			t.Fatal(err)
		}
		if !st.APIPending && st.ToolPending == nil && len(st.Responses) == 1 && len(st.Messages) > 0 && st.Messages[len(st.Messages)-1].Role == "tool_results" {
			durable = &st
			break
		}
	}
	if durable == nil {
		t.Fatal("missing settled checkpoint between the two model calls")
	}
	if durable.V == nil || *durable.V != 2 || durable.ProviderID() != ID {
		t.Fatalf("unexpected durable header: %s", durable.String())
	}

	client := newFakeHTTP()
	client.enqueueBytes(200, http.Header{"Content-Type": []string{"text/event-stream"}}, providerFinalTextStream("workspace has two files"))
	provider := mustLuna(t, client.Port)
	if !provider.CheckpointMatchesModel(durable) {
		t.Fatal("CheckpointMatchesModel returned false")
	}
	stop, executed, resumedSent, encoded, _ := runTurnHarness(t, provider, OfficialEndpoint, durable, 8)
	if stop.Kind != core.StopEndTurn {
		t.Fatalf("expected EndTurn, got %+v", stop)
	}
	if len(executed) != 0 {
		t.Fatalf("tools already completed were re-run: %+v", executed)
	}
	if len(resumedSent) != 1 || !bytes.Equal(resumedSent[0], sent[1]) {
		t.Fatal("resumed request bytes differ from uninterrupted second request")
	}
	gotMsgs, _ := serdejson.MarshalString(durable.Messages)
	wantMsgs, _ := serdejson.MarshalString(finished.Messages)
	if gotMsgs != wantMsgs {
		t.Fatalf("messages mismatch:\ngot=%s\nwant=%s", gotMsgs, wantMsgs)
	}
	again, err := provider.Encode("medium", "You are a careful assistant.", finished.Messages[:len(finished.Messages)-1], nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.Hash() != encoded[0].Hash() {
		t.Fatalf("hash mismatch: %s vs %s", again.Hash(), encoded[0].Hash())
	}
}

type foreignQuotedRequest struct{}

func (foreignQuotedRequest) Hash() string  { return "foreign" }
func (foreignQuotedRequest) Speed() string { return "standard" }
func (foreignQuotedRequest) Model() string { return "claude-opus-5-5" }

func TestACheckpointOrRequestOfAnotherProviderIsRefusedWithoutAnyNetworkCall(t *testing.T) {
	client := newFakeHTTP()
	openai := mustLuna(t, client.Port)
	claudeMessages := []core.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: []any{map[string]any{"type": "text", "text": "hello"}}},
	}
	legacy := &core.State{Messages: claudeMessages}
	anth := "anthropic"
	v2 := uint64(2)
	tagged := &core.State{Messages: claudeMessages, V: &v2, Provider: &anth}
	if openai.CheckpointMatchesModel(legacy) || openai.CheckpointMatchesModel(tagged) {
		t.Fatal("OpenAI provider matched Claude checkpoint")
	}
	if _, err := openai.Encode("medium", "sys", claudeMessages, nil); err == nil {
		t.Fatal("OpenAI provider encoded Claude messages")
	}
	if _, err := openai.Send(context.Background(), testTransport(OfficialEndpoint), foreignQuotedRequest{}, nil); apiErrorOf(t, err).Code != core.CodeInvalidRequest {
		t.Fatalf("expected CodeInvalidRequest for foreign request, got %v", err)
	}
	if _, err := (OpenAiQuote{}).Reserve(foreignQuotedRequest{}); !errors.Is(err, &core.QuoteError{Kind: core.QuoteInvalidRequest}) {
		t.Fatalf("expected QuoteInvalidRequest for foreign request, got %v", err)
	}
	if len(client.Port.Seen()) != 0 {
		t.Fatal("nothing should reach the network")
	}
}

func TestEncryptedReasoningIsReplayedButNeverVisibleOrDebugPrinted(t *testing.T) {
	bodies, sent, state, _, _ := runFullTurn(t)
	if !strings.Contains(string(sent[1]), providerEnc) {
		t.Fatal("encrypted reasoning missing from second wire request")
	}
	bodyStr, _ := serdejson.MarshalString(bodies[1])
	if !strings.Contains(bodyStr, providerEnc) {
		t.Fatal("encrypted reasoning missing from decoded body")
	}
	for _, r := range state.Responses {
		if strings.Contains((OpenAiCodec{}).VisibleText(r), providerEnc) {
			t.Fatal("encrypted reasoning leaked into visible text")
		}
	}
	client := newFakeHTTP()
	client.enqueueBytes(400, http.Header{"Content-Type": []string{"application/json"}}, []byte(`{"error":{"code":"invalid_request_error","message":"bad input"}}`))
	provider := mustLuna(t, client.Port)
	req, err := provider.Encode("medium", "sys", state.Messages[:len(state.Messages)-1], nil)
	if err != nil {
		t.Fatal(err)
	}
	meta := fmt.Sprintf("%s %s %s %+v", req.Hash(), req.Speed(), req.Model(), req)
	if strings.Contains(meta, providerEnc) {
		t.Fatalf("request leaked encrypted content: %s", meta)
	}
	ri, err := NewReplayItem(providerReasoningItem())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ri.String(), providerEnc) || strings.Contains(ri.GoString(), providerEnc) {
		t.Fatalf("ReplayItem leaked encrypted content: %s", ri.String())
	}
	_, sendErr := provider.Send(context.Background(), testTransport(OfficialEndpoint), req, nil)
	if sendErr == nil {
		t.Fatal("expected 400 error")
	}
	errStr := fmt.Sprintf("%+v %#v", sendErr, sendErr)
	if strings.Contains(errStr, providerEnc) || strings.Contains(errStr, providerFakeKey) {
		t.Fatalf("error leaked secret: %s", errStr)
	}
}

func TestQuotesReserveAnUpperBoundAndSettleOnTheActualUsage(t *testing.T) {
	_, _, state, _, _ := runFullTurn(t)
	provider := mustLuna(t, newFakeHTTP().Port)
	req, err := provider.Encode("medium", "You are a careful assistant.", state.Messages[:1], nil)
	if err != nil {
		t.Fatal(err)
	}
	wireLen := uint64(len(req.(*OpenAiRequest).Wire()))
	reserved, err := (OpenAiQuote{}).Reserve(req)
	if err != nil {
		t.Fatal(err)
	}
	bound := wireLen + InputMarginTokens
	expected := int64((bound*250_000 + 4096*500_000 + 999_999) / 1_000_000)
	if q, err := QuoteUpperBound("gpt-6-luna", bound, 4096); err != nil || int64(q) != expected {
		t.Fatalf("q=%d expected=%d err=%v", q, expected, err)
	}
	if reserved.ReservedMicrousd != expected || reserved.PricingVersion != "gpt-6-luna-standard-2026-11-18" {
		t.Fatalf("reserved=%+v want=%d", reserved, expected)
	}
	if req.Speed() != "standard" || req.Model() != "gpt-6-luna" {
		t.Fatalf("speed=%q model=%q", req.Speed(), req.Model())
	}

	settled, err := (OpenAiQuote{}).Settle(req, state.Responses[0])
	if err != nil {
		t.Fatal(err)
	}
	cost := int64((900*100_000 + 200*10_000 + 100*125_000 + 80*500_000 + 999_999) / 1_000_000)
	if settled.EstimatedMicrousd != cost || settled.ActualSpeed == nil || *settled.ActualSpeed != "standard" {
		t.Fatalf("settled=%+v want=%d", settled, cost)
	}
	if settled.EstimatedMicrousd > reserved.ReservedMicrousd {
		t.Fatal("settled exceeded reserved")
	}
	if prob := provider.UsageProblem(req, state.Responses[0]); prob != nil {
		t.Fatalf("unexpected usage problem: %s", *prob)
	}

	withUsage := func(u any) core.Response {
		r := state.Responses[0]
		r.Usage = u
		return r
	}
	tooMuchIn := withUsage(map[string]any{"input_tokens": bound + 1, "cached_tokens": 0, "cache_write_tokens": 0, "cache_write_12h_tokens": 0, "output_tokens": 1, "reasoning_tokens": 0})
	tooMuchOut := withUsage(map[string]any{"input_tokens": 10, "cached_tokens": 0, "cache_write_tokens": 0, "cache_write_12h_tokens": 0, "output_tokens": 5000, "reasoning_tokens": 0})
	for _, bad := range []core.Response{tooMuchIn, tooMuchOut} {
		if _, err := (OpenAiQuote{}).Settle(req, bad); !errors.Is(err, &core.QuoteError{Kind: core.QuoteUntrustedUsage}) {
			t.Fatalf("expected QuoteUntrustedUsage, got %v", err)
		}
		if provider.UsageProblem(req, bad) == nil {
			t.Fatal("expected UsageProblem != nil")
		}
	}
	otherModel := state.Responses[0]
	otherModel.Model = "gpt-other"
	if _, err := (OpenAiQuote{}).Settle(req, otherModel); !errors.Is(err, &core.QuoteError{Kind: core.QuoteUntrustedUsage}) {
		t.Fatalf("other model: %v", err)
	}

	priority := state.Responses[0]
	priorityUsage := map[string]any{}
	for k, v := range priority.Usage.(map[string]any) {
		priorityUsage[k] = v
	}
	priorityUsage["service_tier"] = "priority"
	priority.Usage = priorityUsage
	if _, err := (OpenAiQuote{}).Settle(req, priority); !errors.Is(err, &core.QuoteError{Kind: core.QuoteUntrustedUsage}) {
		t.Fatalf("priority settle: %v", err)
	}
	if prob := provider.UsageProblem(req, priority); prob == nil || !strings.Contains(*prob, "priority") {
		t.Fatalf("priority usage problem=%v", prob)
	}

	defTier := state.Responses[0]
	defUsage := map[string]any{}
	for k, v := range defTier.Usage.(map[string]any) {
		defUsage[k] = v
	}
	defUsage["service_tier"] = "default"
	defTier.Usage = defUsage
	if got, err := (OpenAiQuote{}).Settle(req, defTier); err != nil || got.EstimatedMicrousd != cost {
		t.Fatalf("default tier settle=%+v err=%v", got, err)
	}
}

func TestTheReservedAmountEqualsPricingQuoteRequestForTheSameRequest(t *testing.T) {
	_, sent, state, _, _ := runFullTurn(t)
	provider := mustLuna(t, newFakeHTTP().Port)
	longMsgs := []core.Message{{Role: "user", Content: strings.Repeat("x", 300_000)}}
	cases := []struct {
		label      string
		transcript []core.Message
		effort     string
	}{
		{"first request", state.Messages[:1], "medium"},
		{"with tool results", state.Messages[:len(state.Messages)-1], "medium"},
		{"another effort", state.Messages[:1], "max"},
		{"over the long-context threshold", longMsgs, "low"},
	}
	for _, c := range cases {
		request, err := provider.RequestFor(c.effort, "You are a careful assistant.", c.transcript)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := provider.Encode(c.effort, "You are a careful assistant.", c.transcript, nil)
		if err != nil {
			t.Fatal(err)
		}
		rawReq, err := request.Body()
		if err != nil {
			t.Fatal(err)
		}
		wire := encoded.(*OpenAiRequest).Wire()
		if !bytes.Equal(rawReq, wire) {
			t.Fatalf("%s: wire mismatch", c.label)
		}
		expected, err := QuoteRequest(&request)
		if err != nil {
			t.Fatal(err)
		}
		res, err := (OpenAiQuote{}).Reserve(encoded)
		if err != nil {
			t.Fatal(err)
		}
		if res.ReservedMicrousd != int64(expected) {
			t.Fatalf("%s: reserved=%d expected=%d", c.label, res.ReservedMicrousd, expected)
		}
	}
	secondReq, _ := provider.RequestFor("medium", "You are a careful assistant.", state.Messages[:len(state.Messages)-1])
	secondBody, _ := secondReq.Body()
	if !bytes.Equal(secondBody, sent[1]) {
		t.Fatal("second request wire mismatch")
	}
	longReq, _ := provider.RequestFor("low", "You are a careful assistant.", longMsgs)
	longBody, _ := longReq.Body()
	longBound, _ := InputTokenBound("gpt-6-luna", len(longBody))
	if longBound <= GPT6Luna20261118.LongContextOver {
		t.Fatalf("longBound=%d did not exceed threshold", longBound)
	}
	huge := []core.Message{{Role: "user", Content: strings.Repeat("x", 1_100_000)}}
	hugeEnc, err := provider.Encode("medium", "You are a careful assistant.", huge, nil)
	if err != nil {
		t.Fatal(err)
	}
	hugeReq, _ := provider.RequestFor("medium", "You are a careful assistant.", huge)
	expectedHuge, err := QuoteRequest(&hugeReq)
	if err != nil {
		t.Fatal(err)
	}
	resHuge, err := (OpenAiQuote{}).Reserve(hugeEnc)
	if err != nil || resHuge.ReservedMicrousd != int64(expectedHuge) {
		t.Fatalf("huge reserve=%+v want=%d err=%v", resHuge, expectedHuge, err)
	}
}

func TestACompletedResponseWithoutUsageIsRefusedAndNeverSettledAsFree(t *testing.T) {
	client := newFakeHTTP()
	client.enqueueBytes(200, http.Header{"Content-Type": []string{"text/event-stream"}}, twoToolsStream(nil))
	provider := mustLuna(t, client.Port)
	req, err := provider.Encode("medium", "sys", freshState().Messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, sendErr := provider.Send(context.Background(), testTransport(OfficialEndpoint), req, nil)
	if ae := apiErrorOf(t, sendErr); ae.Code != core.CodeInvalidResponseDetail || !strings.Contains(ae.Detail, "usage") {
		t.Fatalf("expected CodeInvalidResponseDetail(usage), got %v", sendErr)
	}
	if provider.DefinitiveRejection(sendErr) {
		t.Fatal("missing usage must not be definitive rejection")
	}
	unbilled := core.Response{
		ID:         "r",
		Model:      "gpt-6-luna",
		Content:    []any{messageItem("partial")},
		StopReason: "incomplete:max_output_tokens",
		Usage:      nil,
	}
	if prob := provider.InvalidContentReason(unbilled, &core.State{}); prob != nil {
		t.Fatalf("unexpected content problem: %s", *prob)
	}
	if _, err := (OpenAiQuote{}).Settle(req, unbilled); !errors.Is(err, &core.QuoteError{Kind: core.QuoteUntrustedUsage}) {
		t.Fatalf("expected QuoteUntrustedUsage, got %v", err)
	}
	if prob := provider.UsageProblem(req, unbilled); prob == nil || !strings.Contains(*prob, "usage") {
		t.Fatalf("expected usage problem, got %v", prob)
	}
}

func TestUpstreamFailuresAreClassifiedAndOnlyClearRejectionsAreDefinitive(t *testing.T) {
	client := newFakeHTTP()
	provider := mustLuna(t, client.Port)
	req, err := provider.Encode("medium", "sys", freshState().Messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	sendOne := func(status int, h http.Header, body []byte) error {
		client.enqueueBytes(status, h, body)
		_, err := provider.Send(context.Background(), testTransport(OfficialEndpoint), req, nil)
		return err
	}
	sendJSON := func(status int, h http.Header, v map[string]any) error {
		b, _ := serdejson.Marshal(v)
		if h == nil {
			h = http.Header{"Content-Type": []string{"application/json"}}
		}
		return sendOne(status, h, b)
	}
	kindOf := func(err error) (uint16, string) {
		ae := apiErrorOf(t, err)
		if ae.Code != core.CodeHTTP {
			t.Fatalf("expected CodeHTTP, got %v", err)
		}
		k := ""
		if ae.Kind != nil {
			k = *ae.Kind
		}
		return ae.Status, k
	}

	authErr := sendJSON(401, nil, map[string]any{"error": map[string]any{"code": "invalid_api_key", "message": "Incorrect API key provided: sk-test-FAKE…"}})
	if st, k := kindOf(authErr); st != 401 || k != "authentication_error" || !provider.DefinitiveRejection(authErr) {
		t.Fatalf("401: %v", authErr)
	}

	forbiddenErr := sendJSON(403, nil, map[string]any{"error": map[string]any{"type": "permission_error"}})
	if st, k := kindOf(forbiddenErr); st != 403 || k != "permission_error" {
		t.Fatalf("403: %v", forbiddenErr)
	}

	limitedErr := sendJSON(429, http.Header{"Content-Type": []string{"application/json"}, "Retry-After": []string{"17"}}, map[string]any{"error": map[string]any{"code": "rate_limit_exceeded"}})
	if ae := apiErrorOf(t, limitedErr); ae.Code != core.CodeRateLimited || ae.RetryAfterSecs == nil || *ae.RetryAfterSecs != 17 || !provider.DefinitiveRejection(limitedErr) {
		t.Fatalf("429: %v", limitedErr)
	}

	quotaErr := sendJSON(429, nil, map[string]any{"error": map[string]any{"code": "insufficient_quota"}})
	if st, k := kindOf(quotaErr); st != 429 || k != "insufficient_quota" || !provider.DefinitiveRejection(quotaErr) {
		t.Fatalf("429 quota: %v", quotaErr)
	}

	modelErr := sendJSON(404, nil, map[string]any{"error": map[string]any{"code": "model_not_found"}})
	if st, k := kindOf(modelErr); st != 404 || k != "model_not_found" {
		t.Fatalf("404: %v", modelErr)
	}

	srvErr := sendJSON(503, nil, map[string]any{"error": map[string]any{"code": "server_error"}})
	if provider.DefinitiveRejection(srvErr) {
		t.Fatal("503 should not be definitive rejection")
	}
	toErr := sendJSON(408, nil, map[string]any{})
	if provider.DefinitiveRejection(toErr) {
		t.Fatal("408 should not be definitive rejection")
	}

	failedErr := sendOne(200, http.Header{"Content-Type": []string{"text/event-stream"}}, sseEncode([]map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "r"}},
		{"type": "response.failed", "response": map[string]any{"error": map[string]any{"code": "server_error", "message": "boom"}}},
	}))
	if ae := apiErrorOf(t, failedErr); ae.Code != core.CodeStreamAborted || ae.Kind == nil || *ae.Kind != "server_error" || provider.DefinitiveRejection(failedErr) {
		t.Fatalf("failed stream: %v", failedErr)
	}

	cutErr := sendOne(200, http.Header{"Content-Type": []string{"text/event-stream"}}, sseEncode([]map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "r"}},
	}))
	if apiErrorOf(t, cutErr).Code != core.CodeTransportUnknown || provider.DefinitiveRejection(cutErr) {
		t.Fatalf("cut stream: %v", cutErr)
	}

	cutCall := map[string]any{"type": "function_call", "id": "fc_x", "call_id": "call_X", "name": "bash", "arguments": `{"comm`, "status": "incomplete"}
	incStream := sseEncode([]map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "r"}},
		{"type": "response.incomplete", "response": map[string]any{
			"id":                 "r",
			"status":             "incomplete",
			"incomplete_details": map[string]any{"reason": "max_output_tokens"},
			"output":             []any{messageItem("partial"), cutCall},
			"usage":              usageJSON(100, 0, 0, 4096, 0),
		}},
	})
	client.enqueueBytes(200, http.Header{"Content-Type": []string{"text/event-stream"}}, incStream)
	incResp, err := provider.Send(context.Background(), testTransport(OfficialEndpoint), req, nil)
	if err != nil {
		t.Fatalf("incomplete stream failed: %v", err)
	}
	st := freshState()
	out, err := (OpenAiCodec{}).Accept(st, incResp)
	if err != nil || len(out.Calls) != 0 || out.Stop.Kind != core.StopMaxTokens {
		t.Fatalf("incomplete Accept: out=%+v err=%v", out, err)
	}
	for _, m := range st.Messages {
		if tp, _ := memberString(m.Content, "type"); tp == "function_call" {
			t.Fatal("half call must not be kept for replay")
		}
	}
}

func TestAFailureAfterTheStreamStartedIsNeverADefinitiveRejectionWhateverItsCode(t *testing.T) {
	client := newFakeHTTP()
	provider := mustLuna(t, client.Port)
	req, err := provider.Encode("medium", "sys", freshState().Messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	created := map[string]any{"type": "response.created", "response": map[string]any{"id": "r"}}
	streamCases := []struct {
		label string
		tail  map[string]any
	}{
		{"error event, auth code", map[string]any{"type": "error", "code": "invalid_api_key", "message": "bad key"}},
		{"error event, quota code", map[string]any{"type": "error", "code": "insufficient_quota", "message": "no credit"}},
		{"error event, request code", map[string]any{"type": "error", "code": "invalid_request_error", "message": "bad"}},
		{"failed, model rejected", map[string]any{"type": "response.failed", "response": map[string]any{"error": map[string]any{"code": "model_not_found", "message": "nope"}}}},
		{"failed, rate limit", map[string]any{"type": "response.failed", "response": map[string]any{"error": map[string]any{"code": "rate_limit_exceeded", "message": "slow down"}}}},
	}
	for _, c := range streamCases {
		client.enqueueBytes(200, http.Header{"Content-Type": []string{"text/event-stream"}}, sseEncode([]map[string]any{created, c.tail}))
		_, err := provider.Send(context.Background(), testTransport(OfficialEndpoint), req, nil)
		if ae := apiErrorOf(t, err); ae.Code != core.CodeStreamAborted || ae.Kind == nil {
			t.Fatalf("%s: expected CodeStreamAborted, got %v", c.label, err)
		}
		if provider.DefinitiveRejection(err) {
			t.Fatalf("%s: stream failure must not be definitive", c.label)
		}
	}
	for _, hc := range []struct {
		status uint16
		code   string
	}{
		{401, "invalid_api_key"},
		{403, "permission_denied"},
		{400, "invalid_request_error"},
	} {
		b, _ := serdejson.Marshal(map[string]any{"error": map[string]any{"code": hc.code, "message": "x"}})
		client.enqueueBytes(int(hc.status), http.Header{"Content-Type": []string{"application/json"}}, b)
		_, err := provider.Send(context.Background(), testTransport(OfficialEndpoint), req, nil)
		if ae := apiErrorOf(t, err); ae.Code != core.CodeHTTP || ae.Status != hc.status || !provider.DefinitiveRejection(err) {
			t.Fatalf("%s: expected definitive HTTP %d, got %v", hc.code, hc.status, err)
		}
	}
}

func TestUsageWithoutCacheDetailsSettlesAsZeroButMissingInputOrOutputTokensIsMissingUsage(t *testing.T) {
	client := newFakeHTTP()
	provider := mustLuna(t, client.Port)
	req, err := provider.Encode("medium", "sys", freshState().Messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	client.enqueueBytes(200, http.Header{"Content-Type": []string{"text/event-stream"}}, twoToolsStream(map[string]any{"input_tokens": 1000, "output_tokens": 40}))
	resp, err := provider.Send(context.Background(), testTransport(OfficialEndpoint), req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := asUint64(memberValue(resp.Usage, "cached_tokens")); c != 0 {
		t.Fatalf("cached=%d", c)
	}
	if w, _ := asUint64(memberValue(resp.Usage, "cache_write_tokens")); w != 0 {
		t.Fatalf("cache_write=%d", w)
	}
	settled, err := (OpenAiQuote{}).Settle(req, resp)
	if err != nil {
		t.Fatal(err)
	}
	if settled.EstimatedMicrousd != int64((1000*100_000+40*500_000+999_999)/1_000_000) {
		t.Fatalf("settled=%d", settled.EstimatedMicrousd)
	}
	if prob := provider.UsageProblem(req, resp); prob != nil {
		t.Fatalf("unexpected usage problem: %s", *prob)
	}

	bads := []map[string]any{
		{"output_tokens": 40, "input_tokens_details": map[string]any{"cached_tokens": 0}},
		{"input_tokens": 1000},
		{},
	}
	for _, u := range bads {
		client.enqueueBytes(200, http.Header{"Content-Type": []string{"text/event-stream"}}, twoToolsStream(u))
		_, err := provider.Send(context.Background(), testTransport(OfficialEndpoint), req, nil)
		if ae := apiErrorOf(t, err); ae.Code != core.CodeInvalidResponseDetail || !strings.Contains(ae.Detail, "usage") {
			t.Fatalf("expected CodeInvalidResponseDetail(usage), got %v", err)
		}
		if provider.DefinitiveRejection(err) {
			t.Fatal("missing usage must not be definitive rejection")
		}
	}
}

type rewriteLiveHTTP struct {
	base   ports.APIHTTPPort
	target string
}

func (r rewriteLiveHTTP) PortMode() ports.Mode { return r.base.PortMode() }

func (r rewriteLiveHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	u, err := url.Parse(r.target)
	if err != nil {
		return nil, err
	}
	clone.URL = u
	return r.base.RoundTrip(clone)
}

func TestARedirectIsNeverFollowed(t *testing.T) {
	var elsewhereHits int
	var mu sync.Mutex
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		elsewhereHits++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(providerFinalTextStream("stolen"))
	}))
	defer elsewhere.Close()

	var authHeader string
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authHeader = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Location", elsewhere.URL+"/v1/responses")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTemporaryRedirect)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer redirectSrv.Close()

	provider := mustLuna(t, rewriteLiveHTTP{
		base:   core.NewLiveHTTP(),
		target: redirectSrv.URL + "/v1/responses",
	})
	req, err := provider.Encode("medium", "sys", freshState().Messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, sendErr := provider.Send(context.Background(), testTransport(OfficialEndpoint), req, nil)
	if ae := apiErrorOf(t, sendErr); ae.Code != core.CodeHTTP || ae.Status != 307 {
		t.Fatalf("expected HTTP 307, got %v", sendErr)
	}
	if provider.DefinitiveRejection(sendErr) {
		t.Fatal("307 must not be definitive rejection")
	}
	mu.Lock()
	hits := elsewhereHits
	gotAuth := authHeader
	mu.Unlock()
	if hits != 0 {
		t.Fatalf("redirect target saw %d hits", hits)
	}
	if gotAuth != "Bearer "+providerFakeKey {
		t.Fatalf("unexpected auth header: %q", gotAuth)
	}

	fake := newFakeHTTP()
	fake.enqueueBytes(http.StatusFound, http.Header{"Location": []string{"https://elsewhere.invalid/v1/responses"}}, []byte(`{}`))
	fakeProvider := mustLuna(t, fake.Port)
	_, fakeErr := fakeProvider.Send(context.Background(), testTransport(OfficialEndpoint), req, nil)
	if ae := apiErrorOf(t, fakeErr); ae.Code != core.CodeHTTP || ae.Status != 302 || len(fake.Port.Seen()) != 1 {
		t.Fatalf("expected single 302 call without redirect, got %v (calls=%d)", fakeErr, len(fake.Port.Seen()))
	}

	for _, bad := range []string{
		"http://127.0.0.1:9/v1/responses",
		"http://example.com/v1/responses",
		"http://user:pw@api.openai.com/v1/responses",
		"https://user:pw@api.openai.com/v1/responses",
		"https://api.openai.com/v1/responses#x",
		"https://api.openai.com/v1/responses#",
		"https://evil.com/v1/responses",
		"http://api.openai.com/v1/responses",
		"https://api.openai.com:8443/v1/responses",
		"https:api.openai.com",
		"",
	} {
		if _, err := provider.Send(context.Background(), testTransport(bad), req, nil); apiErrorOf(t, err).Code != core.CodeInvalidRequest {
			t.Fatalf("bad endpoint %q: got %v", bad, err)
		}
	}
	noKey := testTransport(OfficialEndpoint)
	noKey.Key = " "
	if _, err := provider.Send(context.Background(), noKey, req, nil); apiErrorOf(t, err).Code != core.CodeInvalidRequest {
		t.Fatalf("empty key: got %v", err)
	}

	if !validateEndpoint(OfficialEndpoint) || !validateEndpoint("https://api.openai.com:443/v1/responses") {
		t.Fatal("production official endpoint should pass")
	}
	if validateEndpoint("https://evil.com/v1/responses") || validateEndpoint("http://api.openai.com/v1/responses") || validateEndpoint("https://api.openai.com:8443/v1/responses") {
		t.Fatal("non-official endpoint must fail")
	}
}

func TestTheProviderReportsItsIdentityEffortLadderAndRefusesUnapprovedOptions(t *testing.T) {
	provider := mustLuna(t, newFakeHTTP().Port)
	if provider.ID() != "openai" || provider.Model() != "gpt-6-luna" || provider.Effort() != "medium" || provider.OfficialEndpoint() != "https://api.openai.com/v1/responses" {
		t.Fatalf("unexpected metadata: %s %s %s %s", provider.ID(), provider.Model(), provider.Effort(), provider.OfficialEndpoint())
	}
	ladder := []string{"max"}
	for cur := "max"; ; {
		next := provider.LowerEffort(cur)
		if next == cur {
			break
		}
		ladder = append(ladder, next)
		cur = next
	}
	if !slices.Equal(ladder, []string{"max", "xhigh", "high", "medium", "low", "none"}) {
		t.Fatalf("ladder=%v", ladder)
	}
	if provider.LowerEffort("bogus") != "bogus" {
		t.Fatal("LowerEffort(bogus) != bogus")
	}
	bads := []core.SessionOptions{
		{Model: "gpt-unknown", Effort: "medium", MaxOutputTokens: 4096},
		{Model: "gpt-6-luna", Effort: "ultra", MaxOutputTokens: 4096},
		{Model: "gpt-6-luna", Effort: "medium", MaxOutputTokens: 0},
		{Model: "gpt-6-luna", Effort: "medium", MaxOutputTokens: 4096, Extras: anthropic.Extras{}},
	}
	for _, opt := range bads {
		if _, err := withStandardPricing(opt, nil, nil); err == nil {
			t.Fatalf("expected error for %+v", opt)
		}
	}
	if _, err := provider.Encode("ultra", "sys", freshState().Messages, nil); err == nil {
		t.Fatal("expected Encode error for ultra effort")
	}
	if _, err := provider.Encode("medium", "sys", nil, nil); err == nil {
		t.Fatal("expected Encode error for empty transcript")
	}
	orphan := []core.Message{
		{Role: "user", Content: "hi"},
		{Role: "tool_results", Content: map[string]any{"results": []any{map[string]any{"call_id": "call_Z", "output": "x", "is_error": false}}}},
	}
	if _, err := provider.Encode("medium", "sys", orphan, nil); err == nil {
		t.Fatal("expected Encode error for orphan tool_results")
	}
}

func TestTheCodecRejectsDuplicateOrAlreadyCompletedCallIDsAndKeepsNotesWithTheResults(t *testing.T) {
	mkResp := func(items []any) core.Response {
		return core.Response{ID: "r", Model: "gpt-6-luna", Content: items, StopReason: "completed"}
	}
	st := freshState()
	before := len(st.Messages)
	if _, err := (OpenAiCodec{}).Accept(st, mkResp([]any{callItem("fc_1", "call_A", "bash", argsA), callItem("fc_2", "call_A", "bash", argsA)})); err == nil {
		t.Fatal("expected duplicate call_id error")
	}
	if _, err := (OpenAiCodec{}).Accept(st, mkResp([]any{callItem("fc_1", "call_A", "rm_rf", argsA)})); err == nil {
		t.Fatal("expected unknown tool error")
	}
	if _, err := (OpenAiCodec{}).Accept(st, mkResp([]any{callItem("fc_1", "call_A", "bash", "[1,2]")})); err == nil {
		t.Fatal("expected non-object args error")
	}
	st.CompletedToolIDs["call_A"] = struct{}{}
	if _, err := (OpenAiCodec{}).Accept(st, mkResp([]any{callItem("fc_1", "call_A", "bash", argsA)})); err == nil {
		t.Fatal("expected already completed call_id error")
	}
	if len(st.Messages) != before || len(st.Responses) != 0 {
		t.Fatal("rejected response modified state")
	}

	st.CompletedToolIDs = make(map[string]struct{})
	if _, err := (OpenAiCodec{}).Accept(st, mkResp([]any{callItem("fc_1", "call_A", "bash", argsA)})); err != nil {
		t.Fatal(err)
	}
	res := []core.ToolResult{{CallID: "call_A", Output: "ok", IsError: false}}
	(OpenAiCodec{}).PutToolResults(st, res, nil, false)
	(OpenAiCodec{}).PutToolResults(st, res, strPtr("two calls left"), true)
	(OpenAiCodec{}).AppendNote(st, "wrap up now")

	provider := mustLuna(t, newFakeHTTP().Port)
	enc, err := provider.Encode("medium", "sys", st.Messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := serdejson.DecodeAny(string(enc.(*OpenAiRequest).Wire()))
	if err != nil {
		t.Fatal(err)
	}
	input, _ := memberValue(body, "input").([]any)
	if tp, _ := memberString(input[len(input)-2], "type"); tp != "function_call_output" {
		t.Fatalf("expected function_call_output, got %q", tp)
	}
	lastContent, _ := memberValue(input[len(input)-1], "content").([]any)
	if txt, _ := memberString(lastContent[0], "text"); txt != "two calls left\nwrap up now" {
		t.Fatalf("unexpected note text: %q", txt)
	}
}

func TestTheModelTheUpstreamReportsIsCarriedOutAndADifferentOneIsRefused(t *testing.T) {
	mkReply := func(model *string) []byte {
		msg := messageItem("hi")
		resp := map[string]any{
			"id":     "resp_m",
			"status": "completed",
			"output": []any{msg},
			"usage":  usageJSON(900, 0, 0, 30, 0),
		}
		if model != nil {
			resp["model"] = *model
		}
		return sseEncode([]map[string]any{
			{"type": "response.created", "response": map[string]any{"id": "resp_m"}},
			{"type": "response.completed", "response": resp},
		})
	}
	client := newFakeHTTP()
	for _, m := range []*string{
		strPtr("gpt-6-luna-2026-10-01"),
		strPtr("gpt-6-luna"),
		nil,
		strPtr("gpt-6-lunatic"),
		strPtr("gpt-5"),
	} {
		client.enqueueBytes(200, http.Header{"Content-Type": []string{"text/event-stream"}}, mkReply(m))
	}
	provider := mustLuna(t, client.Port)
	req, err := provider.Encode("medium", "sys", freshState().Messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []core.Response
	for i := 0; i < 5; i++ {
		r, err := provider.Send(context.Background(), testTransport(OfficialEndpoint), req, nil)
		if err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		got = append(got, r)
	}
	wantUpstreams := []*string{strPtr("gpt-6-luna-2026-10-01"), strPtr("gpt-6-luna"), nil}
	for i := 0; i < 3; i++ {
		if got[i].Model != "gpt-6-luna" {
			t.Fatalf("case %d model=%q", i, got[i].Model)
		}
		up, hasUp := memberString(got[i].Usage, "upstream_model")
		if wantUpstreams[i] == nil {
			if hasUp {
				t.Fatalf("case %d expected no upstream_model, got %q", i, up)
			}
		} else if !hasUp || up != *wantUpstreams[i] {
			t.Fatalf("case %d upstream=%q want=%q", i, up, *wantUpstreams[i])
		}
		if prob := provider.InvalidContentReason(got[i], &core.State{}); prob != nil {
			t.Fatalf("case %d unexpected invalid content: %s", i, *prob)
		}
		if _, err := (OpenAiQuote{}).Settle(req, got[i]); err != nil {
			t.Fatalf("case %d settle err: %v", i, err)
		}
	}
	for i, bad := range []string{"gpt-6-lunatic", "gpt-5"} {
		resp := got[3+i]
		if resp.Model != bad {
			t.Fatalf("bad %s model=%q", bad, resp.Model)
		}
		if prob := provider.InvalidContentReason(resp, &core.State{}); prob == nil || !strings.Contains(*prob, bad) {
			t.Fatalf("bad %s invalid_content_reason=%v", bad, prob)
		}
		if _, err := (OpenAiQuote{}).Settle(req, resp); !errors.Is(err, &core.QuoteError{Kind: core.QuoteUntrustedUsage}) {
			t.Fatalf("bad %s settle=%v", bad, err)
		}
	}
}

func TestTheCodecSettlesEveryToolCallAnInterruptedTurnLeftWithoutAResult(t *testing.T) {
	resp := core.Response{
		ID:         "r",
		Model:      "gpt-6-luna",
		Content:    []any{providerReasoningItem(), callItem("fc_1", "call_A", "bash", argsA), callItem("fc_2", "call_B", "bash", argsA), callItem("fc_3", "call_C", "bash", argsA)},
		StopReason: "completed",
	}
	noneRan := freshState()
	if _, err := (OpenAiCodec{}).Accept(noneRan, resp); err != nil {
		t.Fatal(err)
	}
	if unpaired, err := (OpenAiCodec{}).UnpairedToolCalls(noneRan); err != nil || !slices.Equal(unpaired, []string{"call_A", "call_B", "call_C"}) {
		t.Fatalf("unpaired=%v err=%v", unpaired, err)
	}
	provider := mustLuna(t, newFakeHTTP().Port)
	if _, err := provider.Encode("medium", "sys", noneRan.Messages, nil); err == nil {
		t.Fatal("expected unsettled transcript to fail Encode")
	}
	if n := (OpenAiCodec{}).SettleUnpairedToolCalls(noneRan, "not executed: turn ended"); n != 3 {
		t.Fatalf("settled=%d want=3", n)
	}

	oneRan := freshState()
	if _, err := (OpenAiCodec{}).Accept(oneRan, resp); err != nil {
		t.Fatal(err)
	}
	(OpenAiCodec{}).PutToolResults(oneRan, []core.ToolResult{{CallID: "call_A", Output: "ok", IsError: false}}, nil, false)
	oneRan.CompletedToolIDs["call_A"] = struct{}{}
	oneRan.ToolPending = strPtr("call_B")
	if unpaired, err := (OpenAiCodec{}).UnpairedToolCalls(oneRan); err != nil || !slices.Equal(unpaired, []string{"call_B", "call_C"}) {
		t.Fatalf("oneRan unpaired=%v err=%v", unpaired, err)
	}
	if n := (OpenAiCodec{}).SettleUnpairedToolCalls(oneRan, "not executed: turn ended"); n != 2 {
		t.Fatalf("oneRan settled=%d want=2", n)
	}

	for idx, st := range []*core.State{noneRan, oneRan} {
		if unpaired, err := (OpenAiCodec{}).UnpairedToolCalls(st); err != nil || len(unpaired) != 0 {
			t.Fatalf("state %d still unpaired: %v %v", idx, unpaired, err)
		}
		for _, id := range []string{"call_A", "call_B", "call_C"} {
			if !hasCompletedTool(st, id) {
				t.Fatalf("state %d missing completed %s", idx, id)
			}
		}
		enc, err := provider.Encode("medium", "sys", st.Messages, nil)
		if err != nil {
			t.Fatalf("state %d Encode: %v", idx, err)
		}
		body, err := serdejson.DecodeAny(string(enc.(*OpenAiRequest).Wire()))
		if err != nil {
			t.Fatal(err)
		}
		input, _ := memberValue(body, "input").([]any)
		var outIDs, outTexts []string
		for _, item := range input {
			if tp, _ := memberString(item, "type"); tp == "function_call_output" {
				cid, _ := memberString(item, "call_id")
				txt, _ := memberString(item, "output")
				outIDs = append(outIDs, cid)
				outTexts = append(outTexts, txt)
			}
		}
		if !slices.Equal(outIDs, []string{"call_A", "call_B", "call_C"}) {
			t.Fatalf("state %d outIDs=%v", idx, outIDs)
		}
		for i, cid := range outIDs {
			if cid != "call_A" || st == noneRan {
				if !strings.Contains(outTexts[i], "not executed: turn ended") {
					t.Fatalf("state %d %s output=%q", idx, cid, outTexts[i])
				}
			}
		}
	}
	if n := (OpenAiCodec{}).SettleUnpairedToolCalls(oneRan, "again"); n != 0 {
		t.Fatalf("second settle=%d want=0", n)
	}
	broken := freshState()
	broken.Messages = append(broken.Messages, core.Message{Role: "tool_results", Content: map[string]any{"results": "oops"}})
	if _, err := (OpenAiCodec{}).UnpairedToolCalls(broken); err == nil {
		t.Fatal("expected error for malformed tool_results")
	}
}

func TestAFullOpenAITurnRunsCleanlyUnderRaceDetector(t *testing.T) {
	bodies, _, state, _, executed := runFullTurn(t)
	if len(bodies) != 2 || len(executed) != 2 || len(state.Responses) != 2 {
		t.Fatalf("unexpected counts: bodies=%d executed=%d responses=%d", len(bodies), len(executed), len(state.Responses))
	}
}

func TestFakeAPIHTTPSupportsStreamingCancellationAndTimeout(t *testing.T) {
	client := newFakeHTTP()
	pr, pw := io.Pipe()
	client.enqueue(&http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       pr,
	}, nil)
	provider := mustLuna(t, client.Port)
	req, err := provider.Encode("medium", "sys", freshState().Messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, _ = pw.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n"))
		cancel()
		_ = pw.CloseWithError(context.Canceled)
	}()
	_, sendErr := provider.Send(ctx, testTransport(OfficialEndpoint), req, nil)
	if ae := apiErrorOf(t, sendErr); ae.Code != core.CodeCancelled {
		t.Fatalf("expected CodeCancelled, got %v", sendErr)
	} else if !strings.Contains(ae.Error(), "Cancelled") {
		t.Fatalf("unexpected error string: %v", ae.Error())
	}
}

func TestStreamCreditExhaustedEventsSurfaceClearMessageAndRecord(t *testing.T) {
	creditwatch.Clear(creditwatch.ProviderOpenAI)
	defer creditwatch.Clear(creditwatch.ProviderOpenAI)
	client := newFakeHTTP()
	provider := mustLuna(t, client.Port)
	req, err := provider.Encode("medium", "sys", freshState().Messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	errorEvent := "event: error\ndata: {\"type\":\"error\",\"sequence_number\":2,\"error\":{\"message\":\"You have no credits remaining.\",\"type\":\"insufficient_quota\",\"param\":null,\"code\":\"credit_balance_exhausted\"}}\n\n"
	failedEvent := "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_1\",\"status\":\"failed\",\"error\":{\"type\":\"insufficient_quota\",\"param\":null,\"code\":\"credit_balance_exhausted\",\"message\":\"You have no credits remaining.\"}}}\n\n"
	for name, wire := range map[string]string{"error event": errorEvent, "response.failed": failedEvent} {
		client.enqueueBytes(200, http.Header{"Content-Type": []string{"text/event-stream"}}, []byte(wire))
		_, sendErr := provider.Send(context.Background(), testTransport(OfficialEndpoint), req, nil)
		ae := apiErrorOf(t, sendErr)
		if ae.Code != core.CodeStreamAborted || ae.Kind == nil || *ae.Kind != "credit_balance_exhausted" {
			t.Errorf("%s: %+v", name, ae)
			continue
		}
		if ae.Message == nil || !strings.Contains(*ae.Message, "沒有餘額") {
			t.Errorf("%s: message=%+v", name, ae.Message)
		}
		if creditwatch.Since(creditwatch.ProviderOpenAI) == nil {
			t.Errorf("%s: exhaustion not recorded", name)
		}
		creditwatch.Clear(creditwatch.ProviderOpenAI)
	}
}
