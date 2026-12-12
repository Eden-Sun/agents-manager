package msgtranslate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

const (
	liveClaudeHost    = "api.anthropic.com"
	liveOpenAIHost    = "api.openai.com"
	liveGeminiHost    = "generativelanguage.googleapis.com"
	liveOpenAIKey     = "sk-openai-live-probe-0001"
	liveOpenAIMessage = "PROMPT-ECHO-PROBE account detail"
)

type liveSettings struct{ plan claudeapi.Plan }

func (s liveSettings) Use(_ context.Context, use string) (claudeapi.Plan, bool) {
	return s.plan, use == UseCase
}

type liveKeys struct{}

func (liveKeys) ReadKey(_ context.Context, path string) (string, error) {
	switch path {
	case "ckey":
		return "sk-ant-live-probe-0001", nil
	case "okey":
		return liveOpenAIKey, nil
	case "gkey":
		return "gemini-fixture-key", nil
	}
	return "", errors.New("key file unreadable: missing")
}

type liveReply struct {
	status int
	body   string
}

type liveWire struct {
	mu           sync.Mutex
	hosts        []string
	claude       []liveReply
	gemini       liveReply
	openAI       liveReply
	openAIErr    error
	beforeOpenAI func()
}

func (w *liveWire) handle(req *http.Request) (*http.Response, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hosts = append(w.hosts, req.URL.Host)
	if req.URL.Host == liveGeminiHost {
		return liveResponse(w.gemini), nil
	}
	if req.URL.Host == liveOpenAIHost {
		if w.beforeOpenAI != nil {
			w.beforeOpenAI()
		}
		if w.openAIErr != nil {
			return nil, w.openAIErr
		}
		return liveResponse(w.openAI), nil
	}
	if len(w.claude) == 0 {
		return liveResponse(liveReply{status: 599, body: `{"type":"error"}`}), nil
	}
	r := w.claude[0]
	w.claude = w.claude[1:]
	return liveResponse(r), nil
}

func (w *liveWire) hostsSeen() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.hosts...)
}

func liveResponse(r liveReply) *http.Response {
	return &http.Response{StatusCode: r.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(r.body))}
}

func claudeText(text, model string) liveReply {
	b, _ := json.Marshal(text)
	return liveReply{status: http.StatusOK, body: `{"id":"msg_1","type":"message","role":"assistant","model":"` + model +
		`","content":[{"type":"text","text":` + string(b) + `}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`}
}

func claudeFail(status int) liveReply {
	return liveReply{status: status, body: `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`}
}

func openAIFail(code string) liveReply {
	return liveReply{status: http.StatusBadRequest, body: `{"error":{"message":"` + liveOpenAIMessage + `","type":"invalid_request_error","code":"` + code + `"}}`}
}

func livePlan(maxPerHour uint32) claudeapi.Plan {
	return claudeapi.Plan{
		Enabled: true, MasterEnabled: true, Group: "translate", Model: "claude-haiku-5-5", Effort: "low", MaxPerHour: maxPerHour,
		KeyFile: "ckey", Endpoint: "https://api.anthropic.com/v1/messages", TimeoutMS: 60000,
		OpenAIEnabled: true, OpenAIKeyFile: "okey",
		GeminiEnabled: true, GeminiKeyFile: "gkey",
	}
}

func liveRig(t *testing.T, w *liveWire, maxPerHour uint32) *rig {
	t.Helper()
	r := newRig(t)
	r.use = UseInfo{Effort: "low", Provider: claudeapi.ProviderAnthropic, RetryModel: "gpt-6-luna"}
	clock := portstest.NewFakeClock(1_700_000_000_000)
	port := &portstest.FakeAPIHTTP{Handle: w.handle}
	r.Service.API = &claudeapi.API{
		Settings: liveSettings{livePlan(maxPerHour)}, Keys: liveKeys{},
		Claude:         claudeapi.Client{API: anthropic.Client{HTTP: port}},
		OpenAI:         claudeapi.OpenAIClient{HTTP: port},
		OpenAIEndpoint: "https://api.openai.com/v1/responses",
		Gemini:         claudeapi.GeminiClient{HTTP: port},
		GeminiEndpoint: claudeapi.GeminiOfficialBase,
		Clock:          clock, Ledger: &claudeapi.Ledger{},
		Spend: &claudeapi.SpendLog{Files: localfs.New(), Clock: clock, Path: claudeapi.SpendPath(t.TempDir())},
	}
	return r
}

func TestAFailedUpgradeFallsBackOnceAndTheTranslationIsReturned(t *testing.T) {
	w := &liveWire{claude: []liveReply{claudeText(src504, "claude-haiku-5-5"), claudeText(good, "claude-sonnet-5-5")}, openAI: openAIFail("model_not_found")}
	r := liveRig(t, w, 0)
	out, err := r.Translate(bg, "m_live_fb", src504)
	if err != nil || out["translation"] != good || out["model"] != "claude-sonnet-5-5" ||
		!reflect.DeepEqual(w.hostsSeen(), []string{liveClaudeHost, liveOpenAIHost, liveClaudeHost}) {
		t.Fatal("升級模型被拒時只退回一次預設模型", out, err, w.hostsSeen())
	}
	entry, _ := r.load(bg, r.path("m_live_fb", src504))
	if len(entry.AttemptLog) != 2 || entry.AttemptLog[0].Model != "claude-haiku-5-5" || entry.AttemptLog[0].CostUSD == nil {
		t.Fatal("首次付費的那次要留在紀錄與花費裡", entry.AttemptLog)
	}
}

func TestCancelDuringTheUpgradedCallNeverFallsBack(t *testing.T) {
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	w := &liveWire{claude: []liveReply{claudeText(src504, "claude-haiku-5-5")}, openAIErr: errors.New("connection reset by peer"), beforeOpenAI: cancel}
	r := liveRig(t, w, 0)
	if _, err := r.Translate(ctx, "m_live_cancel", src504); err == nil || len(w.hostsSeen()) != 2 {
		t.Fatal("取消後不得再送 fallback", err, w.hostsSeen())
	}
}

func TestTheHourlyBudgetNeverFallsBack(t *testing.T) {
	w := &liveWire{claude: []liveReply{claudeText(src504, "claude-haiku-5-5")}, openAI: openAIFail("model_not_found")}
	r := liveRig(t, w, 1)
	_, err := r.Translate(bg, "m_live_budget", src504)
	if err == nil || err.Status != 502 || len(w.hostsSeen()) != 1 || !strings.Contains(err.Body["message"].(string), "openai api hourly budget") {
		t.Fatal("每小時用盡時不得退回", err, w.hostsSeen())
	}
}

func TestAFailedFallbackReturnsAClearError(t *testing.T) {
	w := &liveWire{claude: []liveReply{claudeText(src504, "claude-haiku-5-5"), claudeFail(529)}, openAI: openAIFail("model_not_found")}
	r := liveRig(t, w, 0)
	_, err := r.Translate(bg, "m_live_both", src504)
	if err == nil || err.Status != 502 || len(w.hostsSeen()) != 3 || !strings.Contains(err.Body["message"].(string), "translate_failed: claude api server error (HTTP 529)") {
		t.Fatal("退回也失敗時要給出清楚的錯誤", err, w.hostsSeen())
	}
}

func TestNoFallbackWhenTheUpgradedModelIsAlreadyTheFallback(t *testing.T) {
	w := &liveWire{claude: []liveReply{claudeText(src504, "claude-haiku-5-5"), claudeFail(529)}}
	r := liveRig(t, w, 0)
	r.use.RetryModel = "claude-sonnet-5-5"
	if _, err := r.Translate(bg, "m_live_same", src504); err == nil || len(w.hostsSeen()) != 2 {
		t.Fatal("重試模型已是預設模型時不再多送一次", err, w.hostsSeen())
	}
}

func TestTheOpenAIFailureLogsTheCodeAndNoSecret(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	w := &liveWire{claude: []liveReply{claudeText(src504, "claude-haiku-5-5"), claudeText(good, "claude-sonnet-5-5")}, openAI: openAIFail("model_not_found")}
	r := liveRig(t, w, 0)
	if _, err := r.Translate(bg, "m_live_log", src504); err != nil {
		t.Fatal(err)
	}
	logs := buf.String()
	if !strings.Contains(logs, "model_not_found") || !strings.Contains(logs, "status=400") ||
		strings.Contains(logs, liveOpenAIKey) || strings.Contains(logs, "PROMPT-ECHO-PROBE") {
		t.Fatal("日誌要有錯誤代碼、不得有金鑰或原始內容", logs)
	}
}

func TestOpenAINoCreditsFallsBackToClaudeOnce(t *testing.T) {
	credit := liveReply{status: http.StatusTooManyRequests, body: `{"error":{"message":"You have no credits remaining.","type":"insufficient_quota","param":null,"code":"credit_balance_exhausted"}}`}
	w := &liveWire{claude: []liveReply{claudeText(src504, "claude-haiku-5-5"), claudeText(good, "claude-sonnet-5-5")}, openAI: credit}
	r := liveRig(t, w, 0)
	out, err := r.Translate(bg, "m_live_credit_fb", src504)
	if err != nil || out["translation"] != good || out["model"] != "claude-sonnet-5-5" ||
		!reflect.DeepEqual(w.hostsSeen(), []string{liveClaudeHost, liveOpenAIHost, liveClaudeHost}) {
		t.Fatal("OpenAI 餘額用完要退回 Claude 一次並回傳譯文", out, err, w.hostsSeen())
	}
}

func TestGeminiFailureFallsBackToClaudeOnce(t *testing.T) {
	for _, gemini := range []liveReply{
		{status: http.StatusPaymentRequired, body: `{"error":{"code":402,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`},
		{status: http.StatusInternalServerError, body: `{"error":{"code":500,"message":"boom"}}`},
	} {
		w := &liveWire{claude: []liveReply{claudeText(src504, "claude-haiku-5-5"), claudeText(good, "claude-sonnet-5-5")}, gemini: gemini}
		r := liveRig(t, w, 0)
		r.use.Provider = claudeapi.ProviderGemini
		r.use.RetryModel = "gemini-3.8-flash"
		out, err := r.Translate(bg, "m_live_gemini_fb", src504)
		if err != nil || out["translation"] != good || out["model"] != "claude-sonnet-5-5" ||
			!reflect.DeepEqual(w.hostsSeen(), []string{liveClaudeHost, liveGeminiHost, liveClaudeHost}) {
			t.Fatal("Gemini 失敗要退回 Claude 一次並回傳譯文，每個 provider 只送一次", out, err, w.hostsSeen())
		}
	}
}

func TestClaudeNoCreditsWithClaudeRetryModelNeverResends(t *testing.T) {
	credit := liveReply{status: http.StatusBadRequest, body: `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`}
	w := &liveWire{claude: []liveReply{claudeText(src504, "claude-haiku-5-5"), credit, claudeText(good, "claude-sonnet-5-5")}}
	r := liveRig(t, w, 0)
	r.use.RetryModel = "claude-opus-5-5"
	if _, err := r.Translate(bg, "m_live_credit_same", src504); err == nil || len(w.hostsSeen()) != 2 {
		t.Fatal("同 provider 餘額不足不得再送第二次", err, w.hostsSeen())
	}
}
