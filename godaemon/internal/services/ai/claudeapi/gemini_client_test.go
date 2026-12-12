package claudeapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const geminiTestEndpoint = "https://generativelanguage.googleapis.com/v1beta/models/gemini-3.8-flash:generateContent"

type geminiWire struct {
	calls   atomic.Int32
	status  int
	body    string
	header  http.Header
	gotBody []byte
	gotKey  string
	gotPath string
	block   bool
}

func (w *geminiWire) port() *portstest.FakeAPIHTTP {
	return &portstest.FakeAPIHTTP{Handle: func(r *http.Request) (*http.Response, error) {
		w.calls.Add(1)
		w.gotKey = r.Header.Get("x-goog-api-key")
		w.gotPath = r.URL.Path
		if r.Body != nil {
			w.gotBody, _ = io.ReadAll(r.Body)
		}
		if w.block {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		h := w.header.Clone()
		if h == nil {
			h = http.Header{}
		}
		return &http.Response{StatusCode: w.status, Header: h, Body: io.NopCloser(strings.NewReader(w.body))}, nil
	}}
}

func geminiRequest() Request {
	system := "translate please"
	return Request{Endpoint: geminiTestEndpoint, Key: testKey, Model: "gemini-3.8-flash", Effort: "low", MaxTokens: 300, Timeout: 30 * time.Second, System: &system, Prompt: "hello"}
}

func geminiOKBody(text string) string {
	b, _ := json.Marshal(text)
	return `{"candidates":[{"content":{"parts":[{"text":` + string(b) + `}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":120,"candidatesTokenCount":30,"thoughtsTokenCount":45,"totalTokenCount":195}}`
}

func TestGeminiSuccessCarriesTextAndThoughtsUsage(t *testing.T) {
	w := &geminiWire{status: 200, body: geminiOKBody("譯文")}
	port := w.port()
	out, usage, err := GeminiClient{HTTP: port}.Send(t.Context(), geminiRequest())
	if seen := port.Seen(); len(seen) == 1 {
		w.gotBody = seen[0].Body
	}
	if err != nil || out.Text != "譯文" || out.Model != "gemini-3.8-flash" {
		t.Fatal("gemini success", out, err)
	}
	if usage == nil || *usage.InputTokens != 120 || *usage.OutputTokens != 75 {
		t.Fatal("output must include thoughts tokens", usage)
	}
	if w.calls.Load() != 1 || w.gotKey != testKey {
		t.Fatal("one call, key in x-goog-api-key header only", w.calls.Load(), w.gotKey)
	}
	if !strings.HasSuffix(w.gotPath, "/models/gemini-3.8-flash:generateContent") {
		t.Fatal("generateContent path", w.gotPath)
	}
	var sent struct {
		Contents []struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"contents"`
		SystemInstruction struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"systemInstruction"`
		GenerationConfig struct {
			ThinkingConfig struct {
				ThinkingLevel string `json:"thinkingLevel"`
			} `json:"thinkingConfig"`
		} `json:"generationConfig"`
	}
	if json.Unmarshal(w.gotBody, &sent) != nil || len(sent.Contents) != 1 || sent.Contents[0].Parts[0].Text != "hello" ||
		sent.SystemInstruction.Parts[0].Text != "translate please" || sent.GenerationConfig.ThinkingConfig.ThinkingLevel != "low" {
		t.Fatal("request shape", string(w.gotBody))
	}
}

func TestGeminiThinkingLevelMapping(t *testing.T) {
	for effort, want := range map[string]string{"low": "low", "medium": "medium", "high": "high", "xhigh": "high", "max": "high", "minimal": "low", "": "low"} {
		if got := geminiThinkingLevel(effort); got != want {
			t.Fatalf("effort %q -> %q, want %q", effort, got, want)
		}
	}
}

func TestGemini402MarksExhaustedOnceAndIsNotResent(t *testing.T) {
	creditwatch.Clear(creditwatch.ProviderGemini)
	t.Cleanup(func() { creditwatch.Clear(creditwatch.ProviderGemini) })
	w := &geminiWire{status: 402, body: `{"error":{"code":402,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`}
	_, _, err := GeminiClient{HTTP: w.port()}.Send(t.Context(), geminiRequest())
	if err == nil || err.Kind != KindNoCredits || err.Status != 402 || err.Provider != ProviderGemini {
		t.Fatal("402 kind", err)
	}
	if creditwatch.Since(creditwatch.ProviderGemini) == nil {
		t.Fatal("402 must record gemini exhausted")
	}
	if w.calls.Load() != 1 {
		t.Fatal("exactly one paid call", w.calls.Load())
	}
	if strings.Contains(err.Error(), testKey) {
		t.Fatal("error must not contain the key")
	}
}

func TestGemini429RateLimitedOnce(t *testing.T) {
	w := &geminiWire{status: 429, body: `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`, header: http.Header{"Retry-After": {"17"}}}
	_, _, err := GeminiClient{HTTP: w.port()}.Send(t.Context(), geminiRequest())
	if err == nil || err.Kind != KindRateLimited || err.RetryAfterSecs == nil || *err.RetryAfterSecs != 17 {
		t.Fatal("429 kind", err)
	}
	if w.calls.Load() != 1 {
		t.Fatal("exactly one paid call", w.calls.Load())
	}
}

func TestGemini5xxIsServerErrorOnce(t *testing.T) {
	w := &geminiWire{status: 500, body: `{"error":{"code":500}}`}
	_, _, err := GeminiClient{HTTP: w.port()}.Send(t.Context(), geminiRequest())
	if err == nil || err.Kind != KindServer || err.Status != 500 {
		t.Fatal("500 kind", err)
	}
	if w.calls.Load() != 1 {
		t.Fatal("exactly one paid call", w.calls.Load())
	}
}

func TestGeminiTimeoutOnce(t *testing.T) {
	w := &geminiWire{block: true}
	req := geminiRequest()
	req.Timeout = 50 * time.Millisecond
	_, _, err := GeminiClient{HTTP: w.port()}.Send(context.Background(), req)
	if err == nil || err.Kind != KindTimeout {
		t.Fatal("timeout kind", err)
	}
	if w.calls.Load() != 1 {
		t.Fatal("exactly one paid call", w.calls.Load())
	}
}

func TestGeminiEmptyMaxTokensAndSafetyAreRejectedOnce(t *testing.T) {
	cases := map[string]string{
		"empty":      `{"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5}}`,
		"max_tokens": `{"candidates":[{"content":{"parts":[{"text":"partial"}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2}}`,
		"safety":     `{"candidates":[{"content":{"parts":[{"text":"x"}]},"finishReason":"SAFETY"}],"usageMetadata":{"promptTokenCount":5}}`,
		"blocked":    `{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":5}}`,
	}
	for name, body := range cases {
		w := &geminiWire{status: 200, body: body}
		out, _, err := GeminiClient{HTTP: w.port()}.Send(t.Context(), geminiRequest())
		if err == nil || err.Kind != KindRejected || out.Text != "" {
			t.Fatalf("%s must be rejected, got out=%v err=%v", name, out, err)
		}
		if w.calls.Load() != 1 {
			t.Fatalf("%s exactly one paid call, got %d", name, w.calls.Load())
		}
	}
}

func TestGeminiNonOfficialEndpointNeverCalls(t *testing.T) {
	w := &geminiWire{status: 200, body: geminiOKBody("x")}
	req := geminiRequest()
	req.Endpoint = "https://example.com/v1beta/models/gemini-3.8-flash:generateContent"
	_, _, err := GeminiClient{HTTP: w.port()}.Send(t.Context(), req)
	if err == nil || err.Kind != KindNetwork {
		t.Fatal("non-official endpoint kind", err)
	}
	if w.calls.Load() != 0 {
		t.Fatal("no call must be made", w.calls.Load())
	}
}

func TestGeminiPricingBoundaryAndThoughtsTokens(t *testing.T) {
	prev := geminiNow
	defer func() { geminiNow = prev }()
	in, out := ptr[int64](1000), ptr[int64](1000)
	usage := Usage{InputTokens: in, OutputTokens: out}
	geminiNow = func() time.Time { return time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC) }
	if micro, ok := CostMicroUSD("gemini-3.8-flash", usage); !ok || micro != 4500 {
		t.Fatal("flash before 2027-01-01", micro, ok)
	}
	geminiNow = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	if micro, ok := CostMicroUSD("gemini-3.8-flash", usage); !ok || micro != 9000 {
		t.Fatal("flash from 2027-01-01", micro, ok)
	}
	geminiNow = func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) }
	if micro, ok := CostMicroUSD("gemini-4-hydrogen", usage); !ok || micro != 9000 {
		t.Fatal("hydrogen flat price", micro, ok)
	}
	if _, ok := CostMicroUSD("gemini-3.8-flash-lite", usage); ok {
		t.Fatal("unapproved model must not be priced")
	}
}

func geminiPlan() Plan {
	return Plan{Enabled: true, MasterEnabled: true, Group: "translate", Model: "gemini-3.8-flash", Effort: "low", MaxPerHour: 100,
		KeyFile: "key", Endpoint: "https://api.anthropic.com/v1/messages", TimeoutMS: 60000,
		GeminiEnabled: true, GeminiKeyFile: "gkey"}
}

func geminiDispatchAPI(t *testing.T, settings fakeSettings, fake *fakeMessages) *API {
	return &API{Settings: settings, Keys: fakeKeys{"key": "ck", "gkey": "gk"}, Claude: &fakeMessages{t: t}, Gemini: fake,
		GeminiEndpoint: GeminiOfficialBase, Clock: portstest.NewFakeClock(1_700_000_000_000), Ledger: &Ledger{}}
}

func TestGeminiModelOnlyRunsForTranslateUse(t *testing.T) {
	fake := &fakeMessages{t: t, steps: []step{{out: Outcome{Text: "譯文", Model: "gemini-3.8-flash", StopReason: "end_turn", Usage: usage(10, 5)}}}}
	api := geminiDispatchAPI(t, fakeSettings{"message_translate": geminiPlan()}, fake)
	reply, err := api.Complete(t.Context(), useReq("message_translate"), Options{})
	if err != nil || reply.Text != "譯文" || len(fake.seen) != 1 {
		t.Fatal("translate use may run gemini", reply, err, len(fake.seen))
	}
	if fake.seen[0].Key != "gk" || !strings.Contains(fake.seen[0].Endpoint, "/models/gemini-3.8-flash:generateContent") {
		t.Fatal("gemini key and endpoint", fake.seen[0].Endpoint)
	}

	blocked := &fakeMessages{t: t}
	otherPlan := geminiPlan()
	otherPlan.Group = "schedule_outcome"
	api2 := geminiDispatchAPI(t, fakeSettings{"schedule_outcome": otherPlan}, blocked)
	if _, err := api2.Complete(t.Context(), useReq("schedule_outcome"), Options{}); err == nil || err.Kind != KindBadConfig || len(blocked.seen) != 0 {
		t.Fatal("gemini model outside translate group must be rejected without a call", err, len(blocked.seen))
	}

	offPlan := geminiPlan()
	offPlan.GeminiEnabled = false
	off := &fakeMessages{t: t}
	api3 := geminiDispatchAPI(t, fakeSettings{"message_translate": offPlan}, off)
	if _, err := api3.Complete(t.Context(), useReq("message_translate"), Options{}); err == nil || err.Kind != KindGeminiNotConfigured || len(off.seen) != 0 {
		t.Fatal("gemini disabled must not call", err, len(off.seen))
	}
}
