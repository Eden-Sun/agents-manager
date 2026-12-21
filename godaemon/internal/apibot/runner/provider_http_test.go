package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const httpKey = "fixture-not-a-real-key"

func httpOptions() core.Options {
	o := core.DefaultOptions()
	o.Model, o.Effort, o.Fast, o.MaxTokens = testModel, "medium", true, 4096
	return o
}

func wireResponse(content []any, reason string) string {
	raw, _ := serdejson.MarshalString(map[string]any{
		"id": "msg_fixture", "model": testModel, "content": content, "stop_reason": reason,
		"usage": map[string]any{"input_tokens": 10, "output_tokens": 20, "cache_read_input_tokens": 30, "cache_creation_input_tokens": 0, "speed": "fast"},
	})
	return raw
}

type httpScript struct {
	mu      sync.Mutex
	replies []string
	status  int
	headers []http.Header
}

func (s *httpScript) handle(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.headers = append(s.headers, req.Header.Clone())
	body := `null`
	if len(s.replies) > 0 {
		body, s.replies = s.replies[0], s.replies[1:]
	}
	status := s.status
	if status == 0 {
		status = 200
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (s *httpScript) seenBodies(t *testing.T, fake *portstest.FakeAPIHTTP) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range fake.Seen() {
		v, err := serdejson.DecodeAny(string(r.Body))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, v.(map[string]any))
	}
	return out
}

func httpTransport(endpoint string) core.Transport {
	return core.Transport{Endpoint: endpoint, Key: httpKey, Timeout: 2 * time.Second, MaxResponseBytes: 64 * 1024}
}

var stableSystem = []any{map[string]any{"type": "text", "text": "stable rules", "cache_control": map[string]any{"type": "ephemeral"}}}

type httpModel struct{ p *anthropic.Provider }

func (m httpModel) Complete(ctx context.Context, messages []core.Message) (core.Response, error) {
	req, err := m.p.Encode(m.p.Effort(), stableSystem, messages, nil)
	if err != nil {
		return core.Response{}, err
	}
	return m.p.Send(ctx, httpTransport(anthropic.OfficialEndpoint), req, nil)
}

func newHTTPProvider(script *httpScript, options core.Options) (*anthropic.Provider, *portstest.FakeAPIHTTP) {
	fake := &portstest.FakeAPIHTTP{Handle: script.handle}
	return anthropic.NewProvider(options, nil, fake, newClock()), fake
}

func TestFullHTTPLoopPreservesThinkingAndPairsAllToolsBeforeNextRequest(t *testing.T) {
	t.Parallel()
	thinking := map[string]any{"type": "thinking", "thinking": "", "signature": "unchanged-signature", "extension": map[string]any{"x": 1}}
	script := &httpScript{replies: []string{
		wireResponse([]any{thinking,
			map[string]any{"type": "tool_use", "id": "t1", "name": "bash", "input": map[string]any{"command": "pwd"}},
			map[string]any{"type": "tool_use", "id": "t2", "name": "str_replace_based_edit_tool", "input": map[string]any{"command": "view", "path": "x"}}}, "tool_use"),
		wireResponse([]any{textBlock("done")}, "end_turn"),
	}}
	prov, fake := newHTTPProvider(script, httpOptions())
	state := core.State{Messages: []core.Message{{Role: "user", Content: "fixture"}}}
	tools, journal := &fakeTools{}, &memJournal{}
	halt, err := Run(context.Background(), anthropic.Codec{}, httpModel{prov}, tools, journal, &state, 3)
	if err != nil || halt.Kind != HaltEndTurn {
		t.Fatalf("%v %v", halt, err)
	}
	seen := script.seenBodies(t, fake)
	if len(seen) != 2 {
		t.Fatalf("requests %d", len(seen))
	}
	if seen[0]["model"] != testModel || seen[0]["speed"] != "fast" || seen[0]["output_config"].(map[string]any)["effort"] != "medium" {
		t.Fatalf("first request %v", seen[0])
	}
	binding := seen[0]["thinking"].(map[string]any)["block_binding"].(map[string]any)
	if binding["prefix_mismatch_behavior"] != "drop_block" {
		t.Fatalf("binding %v", binding)
	}
	if _, has := seen[0]["tools"].([]any)[0].(map[string]any)["input_schema"]; has {
		t.Fatal("the first tool must not carry input_schema")
	}
	msgs := seen[1]["messages"].([]any)
	if !sameJSON(msgs[1].(map[string]any)["content"].([]any)[0], any(thinking)) && marshalSorted(t, msgs[1].(map[string]any)["content"].([]any)[0]) != marshalSorted(t, thinking) {
		t.Fatal("thinking block must be replayed unchanged")
	}
	results := msgs[2].(map[string]any)["content"].([]any)
	if results[0].(map[string]any)["tool_use_id"] != "t1" || results[1].(map[string]any)["tool_use_id"] != "t2" {
		t.Fatalf("results %v", results)
	}
	if state.Responses[0].Usage.(map[string]any)["speed"] != "fast" || len(tools.ids()) != 2 {
		t.Fatal("usage speed and tool count")
	}
	paused := false
	for _, s := range journal.snapshots {
		if s.ToolPending != nil && *s.ToolPending == "t1" {
			paused = true
		}
	}
	if !paused || state.APIPending || state.ToolPending != nil {
		t.Fatalf("journal %v pending %v %v", paused, state.APIPending, state.ToolPending)
	}
}

func marshalSorted(t *testing.T, v any) string {
	t.Helper()
	s, err := serdejson.MarshalSortedString(v)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestHTTPLoopCompactionHeadersContextManagementAndThinkingStrip(t *testing.T) {
	t.Parallel()
	script := &httpScript{replies: []string{
		wireResponse([]any{
			map[string]any{"type": "thinking", "thinking": "secret thought", "signature": "sig1"},
			map[string]any{"type": "compaction", "content": "compacted history"},
			map[string]any{"type": "tool_use", "id": "t1", "name": "bash", "input": map[string]any{"command": "echo 1"}}}, "tool_use"),
		wireResponse([]any{textBlock("done")}, "end_turn"),
	}}
	opts := httpOptions()
	opts.CompactAtInputTokens = 150_000
	prov, fake := newHTTPProvider(script, opts)
	state := core.State{Messages: []core.Message{{Role: "user", Content: "fixture"}}}
	halt, err := Run(context.Background(), anthropic.Codec{}, httpModel{prov}, &fakeTools{}, &memJournal{}, &state, 3)
	if err != nil || halt.Kind != HaltEndTurn {
		t.Fatalf("%v %v", halt, err)
	}
	want := core.ThinkingBindingBeta + "," + core.CompactBeta
	if len(script.headers) != 2 || script.headers[0].Get("anthropic-beta") != want || script.headers[1].Get("anthropic-beta") != want {
		t.Fatalf("headers %v", script.headers)
	}
	seen := script.seenBodies(t, fake)
	edit := seen[0]["context_management"].(map[string]any)["edits"].([]any)[0].(map[string]any)
	if edit["type"] != "compact_20260112" || edit["trigger"].(map[string]any)["value"].(interface{ String() string }).String() != "150000" {
		t.Fatalf("edit %v", edit)
	}
	blocks := seen[1]["messages"].([]any)[0].(map[string]any)["content"].([]any)
	var hasThinking, hasCompaction bool
	for _, b := range blocks {
		switch b.(map[string]any)["type"] {
		case "thinking":
			hasThinking = true
		case "compaction":
			hasCompaction = true
		}
	}
	if hasThinking || !hasCompaction {
		t.Fatalf("second request blocks %v", blocks)
	}
	kept := false
	for _, m := range state.Messages {
		if arr, ok := m.Content.([]any); ok {
			for _, b := range arr {
				if bm, ok := b.(map[string]any); ok && bm["type"] == "compaction" {
					kept = true
				}
			}
		}
	}
	if !kept {
		t.Fatal("the compaction block must stay in the transcript")
	}
}

func TestOnlyTheOfficialEndpointIsAcceptedByTheProvider(t *testing.T) {
	t.Parallel()
	script := &httpScript{}
	prov, fake := newHTTPProvider(script, httpOptions())
	req, err := prov.Encode("medium", "sys", []core.Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{
		"http://127.0.0.1:8080/v1/messages", "http://[::1]/v1/messages", "http://localhost/v1/messages",
		"https://example.com/v1/messages", "http://api.anthropic.com/v1/messages", "https://api.anthropic.com.evil.test/v1/messages",
	} {
		_, err := prov.Send(context.Background(), httpTransport(endpoint), req, nil)
		if ae, ok := err.(*core.APIError); !ok || ae.Code != core.CodeInvalidRequest {
			t.Fatalf("%s: %v", endpoint, err)
		}
	}
	if len(fake.Seen()) != 0 {
		t.Fatal("nothing may reach the network")
	}
}

func TestProviderEncodeReservesAndSettlesThroughDirectGlobal(t *testing.T) {
	t.Parallel()
	prov, _ := newHTTPProvider(&httpScript{}, httpOptions())
	msgs := []core.Message{{Role: "user", Content: "hi"}}
	req, err := prov.Encode("low", "sys", msgs, nil)
	if err != nil {
		t.Fatal(err)
	}
	env, err := core.RequestEnvelopeOf(req)
	if err != nil || env.Options().Effort != "low" || env.Speed() != "fast" {
		t.Fatalf("%v %v", env, err)
	}
	quote, err := prov.QuoteProvider().Reserve(req)
	if err != nil || quote.ReservedMicrousd <= 0 || quote.PricingVersion == "" {
		t.Fatalf("%v %v", quote, err)
	}
	if _, err := prov.Encode("low", "sys", nil, nil); err == nil {
		t.Fatal("an empty transcript must not encode")
	}
	cost := prov.RunningCostMicrousd(core.StreamProgress{InputTokens: 100, OutputTokens: 50})
	if cost == nil || *cost <= 0 {
		t.Fatalf("running cost %v", cost)
	}
	bad := httpOptions()
	bad.Model = "not-a-model"
	if prov2, _ := newHTTPProvider(&httpScript{}, bad); prov2.RunningCostMicrousd(core.StreamProgress{InputTokens: 1}) != nil {
		t.Fatal("an unknown model has no running cost")
	}
}

func TestProviderUsageProblemNamesWhatIsWrong(t *testing.T) {
	t.Parallel()
	prov, _ := newHTTPProvider(&httpScript{}, httpOptions())
	req, _ := prov.Encode("medium", "sys", []core.Message{{Role: "user", Content: "hi"}}, nil)
	good := core.Response{ID: "m", Model: testModel, StopReason: "end_turn", Content: []any{textBlock("x")},
		Usage: map[string]any{"input_tokens": jsonNum("1"), "output_tokens": jsonNum("1"), "speed": "fast", "cache_creation_input_tokens": jsonNum("0"), "cache_read_input_tokens": jsonNum("0")}}
	if p := prov.UsageProblem(req, good); p != nil {
		t.Fatalf("valid usage reported %q", *p)
	}
	wrong := good
	wrong.Model = "other-model"
	if p := prov.UsageProblem(req, wrong); p == nil || !strings.Contains(*p, "回應模型與請求不符") {
		t.Fatalf("model mismatch %v", p)
	}
	if prov.UsageProblem(foreignQuotedRequest{}, good) != nil {
		t.Fatal("a foreign request has no Claude usage problem")
	}
}

type foreignQuotedRequest struct{}

func (foreignQuotedRequest) Hash() string  { return "foreign" }
func (foreignQuotedRequest) Speed() string { return "standard" }
func (foreignQuotedRequest) Model() string { return "gpt-6-luna" }

func TestACheckpointOrRequestOfAnotherProviderIsRefusedWithoutAnyNetworkCall(t *testing.T) {
	t.Parallel()
	script := &httpScript{}
	claude, fake := newHTTPProvider(script, httpOptions())
	quote := core.QuoteProvider(openai.OpenAiQuote{})
	if _, err := ForID(openai.ID, anthropic.SessionOptions(core.DefaultOptions()), quote, fake, newClock()); err == nil {
		t.Fatal("openai must refuse Claude options")
	}
	if _, err := ForID(anthropic.ID, core.SessionOptions{Model: "gpt-6-luna", Effort: "medium", MaxOutputTokens: 4096}, quote, fake, newClock()); err == nil {
		t.Fatal("anthropic must refuse options without Claude extras")
	}
	if _, err := ForID("nope", core.SessionOptions{Model: "gpt-6-luna", Effort: "medium", MaxOutputTokens: 4096}, quote, fake, newClock()); err == nil {
		t.Fatal("unknown provider")
	}
	op, err := ForID(openai.ID, core.SessionOptions{Model: "gpt-6-luna", Effort: "medium", MaxOutputTokens: 4096}, quote, fake, newClock())
	if err != nil {
		t.Fatal(err)
	}
	claudeMessages := []core.Message{{Role: "user", Content: "hi"}, {Role: "assistant", Content: []any{textBlock("hello")}}}
	legacy := &core.State{Messages: claudeMessages}
	tag, v2 := "anthropic", uint64(2)
	tagged := &core.State{Messages: claudeMessages, V: &v2, Provider: &tag}
	if op.CheckpointMatchesModel(legacy) || op.CheckpointMatchesModel(tagged) {
		t.Fatal("openai matched a Claude checkpoint")
	}
	if _, err := op.Encode("medium", "sys", claudeMessages, nil); err == nil {
		t.Fatal("openai encoded Claude messages")
	}
	openaiReq, err := op.Encode("medium", "sys", []core.Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := claude.Send(context.Background(), httpTransport(anthropic.OfficialEndpoint), openaiReq, nil); asAPIError(err) == nil || asAPIError(err).Code != core.CodeInvalidRequest {
		t.Fatalf("claude.Send(openai request): %v", err)
	}
	claudeReq, err := claude.Encode("medium", "sys", []core.Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Send(context.Background(), httpTransport(openai.OfficialEndpoint), claudeReq, nil); asAPIError(err) == nil || asAPIError(err).Code != core.CodeInvalidRequest {
		t.Fatalf("openai.Send(claude request): %v", err)
	}
	if _, err := (openai.OpenAiQuote{}).Reserve(claudeReq); !isQuoteKind(err, core.QuoteInvalidRequest) {
		t.Fatalf("OpenAiQuote.Reserve(claude request): %v", err)
	}
	if _, err := claude.QuoteProvider().Reserve(openaiReq); !isQuoteKind(err, core.QuoteInvalidRequest) {
		t.Fatalf("DirectGlobal.Reserve(openai request): %v", err)
	}
	if len(fake.Seen()) != 0 {
		t.Fatal("nothing may reach the network")
	}
}

func isQuoteKind(err error, kind core.QuoteErrorKind) bool {
	qe, ok := err.(*core.QuoteError)
	return ok && qe.Kind == kind
}

func TestProviderRegistryKnowsExactlyTheShippedProviders(t *testing.T) {
	t.Parallel()
	if !IsKnown("openai") || !IsKnown("anthropic") || IsKnown("gemini") {
		t.Fatal("known set")
	}
	if c, ok := CodecFor("anthropic"); !ok || c == nil {
		t.Fatal("anthropic codec")
	}
	if _, ok := CodecFor("gemini"); ok {
		t.Fatal("unknown codec")
	}
	_, err := ForID("gemini", core.SessionOptions{}, nil, nil, nil)
	pe, ok := err.(*ProviderInitError)
	if !ok || pe.Reason != "unknown_provider" {
		t.Fatalf("%v", err)
	}
}

type realFixture struct {
	*adapterFixture
	fake   *portstest.FakeAPIHTTP
	script *httpScript
	prov   *anthropic.Provider
}

func newRealFixture(t *testing.T, replies []string, status int) *realFixture {
	t.Helper()
	store, _ := testdb.ShadowStore(t, baseSeed)
	script := &httpScript{replies: replies, status: status}
	prov, fake := newHTTPProvider(script, httpOptions())
	cfg := HTTPConfig{Endpoint: anthropic.OfficialEndpoint, Key: FixedKey(httpKey), Timeout: 2 * time.Second, MaxResponseBytes: 64 * 1024}
	tools := &fakeTools{}
	a, err := New(context.Background(), store, newClock(), testIdentity(), prov, "sys", testLimits(), cfg, tools)
	if err != nil {
		t.Fatal(err)
	}
	return &realFixture{adapterFixture: &adapterFixture{t: t, store: store, adapter: a, tools: tools}, fake: fake, script: script, prov: prov}
}

func TestSingleFreshReservationArmsOneShotPermitVerifiedByHTTP(t *testing.T) {
	t.Parallel()
	f := newRealFixture(t, []string{wireResponse([]any{textBlock("ok")}, "end_turn"), wireResponse([]any{textBlock("ok")}, "end_turn")}, 0)
	s := userState("Permit message", true)
	if _, err := f.adapter.Complete(context.Background(), s.Messages); err == nil || len(f.fake.Seen()) != 0 {
		t.Fatal("no send without a reservation")
	}
	mustSave(t, f.adapter, s)
	if _, err := f.adapter.Complete(context.Background(), s.Messages); err != nil {
		t.Fatal(err)
	}
	if _, err := f.adapter.Complete(context.Background(), s.Messages); err == nil {
		t.Fatal("permit is one-shot")
	}
	seen := f.fake.Seen()
	if len(seen) != 1 || seen[0].Header.Get("x-api-key") != httpKey || seen[0].URL != anthropic.OfficialEndpoint {
		t.Fatalf("seen %v", seen)
	}
}

func TestFullHashAndExactWireBodyMatch(t *testing.T) {
	t.Parallel()
	f := newRealFixture(t, []string{wireResponse([]any{textBlock("Wire ok")}, "end_turn")}, 0)
	s := userState("Wire content", true)
	mustSave(t, f.adapter, s)
	altered := []core.Message{{Role: "user", Content: "Altered content"}}
	if _, err := f.adapter.Complete(context.Background(), altered); err == nil || len(f.fake.Seen()) != 0 {
		t.Fatal("an altered transcript must not be sent")
	}
	if _, err := f.adapter.Complete(context.Background(), s.Messages); err != nil {
		t.Fatal(err)
	}
	req, err := f.prov.Encode(f.prov.Effort(), "sys", s.Messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	env, _ := core.RequestEnvelopeOf(req)
	seen := f.fake.Seen()
	if len(seen) != 1 || string(seen[0].Body) != string(env.Wire()) {
		t.Fatalf("wire body differs from the quoted envelope: %s", seen[0].Body)
	}
	if f.one("SELECT request_hash FROM api_bot_attempts WHERE turn_id='t'") != env.Hash() {
		t.Fatal("attempt must carry the envelope hash")
	}
}

func TestDBFailureLeavesZeroHTTPSideEffects(t *testing.T) {
	t.Parallel()
	f := newRealFixture(t, nil, 0)
	f.exec("UPDATE runs SET state='stopped' WHERE id='r'")
	s := userState("Hello DB fail", true)
	if err := f.adapter.Save(context.Background(), &s); err == nil {
		t.Fatal("save must fail")
	}
	if len(f.fake.Seen()) != 0 || f.count("SELECT COUNT(*) FROM api_bot_attempts") != 0 {
		t.Fatal("no side effects")
	}
}

func TestDefinitiveHTTPRejectionSettlesPendingMarkerButServerErrorStaysUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status  int
		body    string
		state   string
		pending bool
	}{
		{400, `{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`, "failed", false},
		{500, `{"type":"error","error":{"type":"api_error","message":"boom"}}`, "unknown", true},
	} {
		f := newRealFixture(t, []string{tc.body}, tc.status)
		s := userState("rejected run", false)
		if _, err := Run(context.Background(), f.adapter.Codec(), f.adapter, f.adapter, f.adapter, &s, 2); err == nil {
			t.Fatalf("status %d", tc.status)
		}
		state, _, reserved := f.attemptRow()
		if state != tc.state || reserved <= 0 {
			t.Fatalf("status %d: %s %d", tc.status, state, reserved)
		}
		if _, _, cp := f.storedCheckpoint(); cp["api_pending"] != tc.pending {
			t.Fatalf("status %d: pending %v", tc.status, cp["api_pending"])
		}
	}
}

func TestMidStreamErrorEventOverHTTPLeavesTheAttemptUnknownAndPending(t *testing.T) {
	t.Parallel()
	body := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"" + testModel + "\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
		"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"
	store, _ := testdb.ShadowStore(t, baseSeed)
	fake := &portstest.FakeAPIHTTP{Handle: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}}
	prov := anthropic.NewProvider(httpOptions(), nil, fake, newClock())
	cfg := HTTPConfig{Endpoint: anthropic.OfficialEndpoint, Key: FixedKey(httpKey), Timeout: 2 * time.Second, MaxResponseBytes: 64 * 1024}
	a, err := New(context.Background(), store, newClock(), testIdentity(), prov, "sys", testLimits(), cfg, &fakeTools{})
	if err != nil {
		t.Fatal(err)
	}
	f := &adapterFixture{t: t, store: store, adapter: a}
	s := userState("stream then abort", false)
	_, err = Run(context.Background(), a.Codec(), a, a, a, &s, 2)
	var re *RunError
	if !asRunError(err, &re) || asAPIError(re.Model) == nil || asAPIError(re.Model).Code != core.CodeStreamAborted {
		t.Fatalf("%v", err)
	}
	state, est, _ := f.attemptRow()
	if state != "unknown" || est != nil {
		t.Fatalf("%s %v", state, est)
	}
	if _, _, cp := f.storedCheckpoint(); cp["api_pending"] != true {
		t.Fatal("must stay pending")
	}
}

func jsonNum(s string) any { return json.Number(s) }
