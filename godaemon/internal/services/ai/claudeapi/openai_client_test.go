package claudeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const openAITestEndpoint = "https://api.openai.com/v1/responses"

type wireBody struct {
	ctx    context.Context
	chunks []string
	every  time.Duration
	end    error
	rest   string
}

var errStall = errors.New("stall")

func (b *wireBody) Read(p []byte) (int, error) {
	if b.rest == "" {
		if len(b.chunks) == 0 {
			if !errors.Is(b.end, errStall) {
				return 0, b.end
			}
			<-b.ctx.Done()
			return 0, b.ctx.Err()
		}
		select {
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		case <-time.After(b.every):
		}
		b.rest, b.chunks = b.chunks[0], b.chunks[1:]
	}
	n := copy(p, b.rest)
	b.rest = b.rest[n:]
	return n, nil
}

func (b *wireBody) Close() error { return nil }

func wired(status int, header http.Header, every time.Duration, end error, chunks ...string) *portstest.FakeAPIHTTP {
	return &portstest.FakeAPIHTTP{Handle: func(r *http.Request) (*http.Response, error) {
		h := header.Clone()
		if h == nil {
			h = http.Header{}
		}
		return &http.Response{StatusCode: status, Header: h, Body: &wireBody{ctx: r.Context(), chunks: chunks, every: every, end: end}}, nil
	}}
}

const (
	openAIUsageJSON = `{"input_tokens":1500,"input_tokens_details":{"cached_tokens":1200,"cache_write_tokens":100},"output_tokens":30,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":1530}`
	openAIMessage   = `{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"譯文","annotations":[]}]}`
	openAIStart     = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n" +
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"message\",\"id\":\"msg_1\",\"role\":\"assistant\",\"content\":[]}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":\"譯文\"}\n\n"
)

func openAIEnd(kind, status, extra, usage string) string {
	if usage != "" {
		extra += `,"usage":` + usage
	}
	return "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":" + openAIMessage + "}\n\n" +
		fmt.Sprintf("event: %s\ndata: {\"type\":%q,\"response\":{\"id\":\"resp_1\",\"status\":%q,\"output\":[%s]%s}}\n\n", kind, kind, status, openAIMessage, extra)
}

func openAIRequest() Request {
	system := "translate"
	return Request{Endpoint: openAITestEndpoint, Key: testKey, Model: "gpt-6-luna", Effort: "low", MaxTokens: 300, Timeout: 30 * time.Second, System: &system, Prompt: "hello"}
}

func TestAnOpenAIAnswerCarriesItsTextAndUsageWithoutCountingTheCacheTwice(t *testing.T) {
	fake := wired(200, nil, 0, io.EOF, openAIStart, openAIEnd("response.completed", "completed", "", openAIUsageJSON))
	got, failed, err := OpenAIClient{HTTP: fake}.Send(t.Context(), openAIRequest())
	n := ptr[int64]
	want := Outcome{Text: "譯文", Model: "gpt-6-luna", StopReason: "end_turn", Usage: &Usage{InputTokens: n(200), OutputTokens: n(30), CacheCreationInputTokens: n(100), CacheReadInputTokens: n(1200)}}
	if err != nil || failed != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v, %v", got, failed, err)
	}
	seen := fake.Seen()
	if len(seen) != 1 || seen[0].URL != openAITestEndpoint || seen[0].Header.Get("Authorization") != "Bearer "+testKey || seen[0].Header.Get("Accept") != "text/event-stream" {
		t.Fatalf("requests = %+v", seen)
	}
	var body map[string]any
	if err := json.Unmarshal(seen[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["stream"] != true || body["store"] != false || body["instructions"] != "translate" || body["max_output_tokens"] != 300.0 || strings.Contains(string(seen[0].Body), testKey) {
		t.Fatalf("body = %s", seen[0].Body)
	}
}

func TestAnOpenAIAnswerWhoseCostIsUnknownHasNoTextAndNoUsage(t *testing.T) {
	twelve := `{"input_tokens":1500,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":100,"cache_write_tokens_details":{"ttl_30m_tokens":0,"ttl_12h_tokens":100}},"output_tokens":30,"total_tokens":1530}`
	for name, row := range map[string]struct{ wire, stop string }{
		"no usage":                   {openAIStart + openAIEnd("response.completed", "completed", "", ""), "missing_usage"},
		"half a usage":               {openAIStart + openAIEnd("response.completed", "completed", "", `{"input_tokens":5}`), "missing_usage"},
		"another service tier":       {openAIStart + openAIEnd("response.completed", "completed", `,"service_tier":"priority"`, openAIUsageJSON), "unpriced_usage"},
		"a cache write nobody asked": {openAIStart + openAIEnd("response.completed", "completed", "", twelve), "unpriced_usage"},
		"stopped by a filter":        {openAIStart + openAIEnd("response.incomplete", "incomplete", `,"incomplete_details":{"reason":"content_filter"}`, openAIUsageJSON), "incomplete"},
		"cut short without a usage":  {openAIStart + openAIEnd("response.incomplete", "incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`, ""), "missing_usage"},
		"not a stream at all":        {"event: response.created\ndata: {bad}\n\n", "protocol_error"},
		"far too long":               {strings.Repeat(": padding\n", 8*1024*1024/10+1), "response_too_large"},
	} {
		got, failed, err := OpenAIClient{HTTP: wired(200, nil, 0, io.EOF, row.wire)}.Send(t.Context(), openAIRequest())
		if err != nil || failed != nil || !reflect.DeepEqual(got, Outcome{Model: "gpt-6-luna", StopReason: row.stop}) {
			t.Errorf("%s: got %+v, %v, %v; want an empty answer for %s", name, got, failed, err, row.stop)
		}
	}
	got, _, err := OpenAIClient{HTTP: wired(200, nil, 0, io.EOF, openAIStart, openAIEnd("response.incomplete", "incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`, openAIUsageJSON))}.Send(t.Context(), openAIRequest())
	if err != nil || got.StopReason != "max_tokens" || got.Text != "譯文" || got.Usage == nil || *got.Usage.OutputTokens != 30 {
		t.Errorf("cut at the token limit: got %+v, %v", got, err)
	}
}

func TestOpenAIFailuresAreClassifiedAndAskedOnlyOnce(t *testing.T) {
	failedEvent := func(code string) string {
		return openAIStart + fmt.Sprintf("event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_1\",\"status\":\"failed\",\"error\":{\"code\":%q,\"message\":\"m\"}}}\n\n", code)
	}
	body := func(code string) string {
		return fmt.Sprintf(`{"error":{"code":%q,"type":"t","message":"echo %s"}}`, code, testKey)
	}
	seven := http.Header{"Retry-After": {"7"}}
	for name, row := range map[string]struct {
		fake   *portstest.FakeAPIHTTP
		kind   Kind
		status uint16
		retry  *uint64
	}{
		"rate limited":              {wired(429, seven, 0, io.EOF, body("rate_limit_exceeded")), KindRateLimited, 0, ptr(uint64(7))},
		"rate limited, no hint":     {wired(429, nil, 0, io.EOF, "not json"), KindRateLimited, 0, nil},
		"out of quota":              {wired(429, seven, 0, io.EOF, body("insufficient_quota")), KindNoCredits, 429, nil},
		"credits exhausted":         {wired(429, nil, 0, io.EOF, body("credit_balance_exhausted")), KindNoCredits, 429, nil},
		"bad key":                   {wired(401, nil, 0, io.EOF, body("invalid_api_key")), KindAuth, 401, nil},
		"not allowed":               {wired(403, nil, 0, io.EOF, body("")), KindAuth, 403, nil},
		"unknown model":             {wired(404, nil, 0, io.EOF, body("model_not_found")), KindRejected, 404, nil},
		"redirected":                {wired(302, nil, 0, io.EOF, ""), KindRejected, 302, nil},
		"server error":              {wired(503, nil, 0, io.EOF, ""), KindServer, 503, nil},
		"unreachable":               {&portstest.FakeAPIHTTP{}, KindNetwork, 0, nil},
		"cut off without an ending": {wired(200, nil, 0, io.EOF, openAIStart), KindNetwork, 0, nil},
		"connection lost midway":    {wired(200, nil, 0, errors.New("reset by "+testKey), openAIStart), KindNetwork, 0, nil},
		"failed: rate limit":        {wired(200, nil, 0, io.EOF, failedEvent("rate_limit_exceeded")), KindRateLimited, 0, nil},
		"failed: out of quota":      {wired(200, nil, 0, io.EOF, failedEvent("insufficient_quota")), KindNoCredits, 429, nil},
		"failed: credits exhausted": {wired(200, nil, 0, io.EOF, failedEvent("credit_balance_exhausted")), KindNoCredits, 429, nil},
		"failed: server error":      {wired(200, nil, 0, io.EOF, failedEvent("server_error")), KindServer, 502, nil},
	} {
		got, failed, err := OpenAIClient{HTTP: row.fake}.Send(t.Context(), openAIRequest())
		if err == nil || err.Kind != row.kind || err.Status != row.status || !reflect.DeepEqual(err.RetryAfterSecs, row.retry) || failed != nil || got != (Outcome{}) {
			t.Errorf("%s: got %+v, %v, %+v", name, got, failed, err)
			continue
		}
		if len(row.fake.Seen()) != 1 || strings.Contains(err.Error()+fmt.Sprintf("%+v", *err), testKey) {
			t.Errorf("%s: sent %d times, error %+v", name, len(row.fake.Seen()), *err)
		}
	}
}

func TestAnOpenAIAnswerHasOneDeadlineFromStartToEnd(t *testing.T) {
	waiting := &portstest.FakeAPIHTTP{Handle: func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}}
	pings := make([]string, 100)
	for i := range pings {
		pings[i] = ": ping\n\n"
	}
	for name, fake := range map[string]*portstest.FakeAPIHTTP{
		"no answer at all":      waiting,
		"stalled midway":        wired(200, nil, time.Second, errStall, openAIStart),
		"kept alive by nothing": wired(200, nil, time.Second, io.EOF, append([]string{openAIStart}, pings...)...),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				_, failed, err := OpenAIClient{HTTP: fake}.Send(t.Context(), openAIRequest())
				if err == nil || err.Kind != KindTimeout || failed != nil || time.Since(start) != 30*time.Second || len(fake.Seen()) != 1 {
					t.Fatalf("got %v, %+v after %s and %d requests", failed, err, time.Since(start), len(fake.Seen()))
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Second/2)
				defer cancel()
				if _, _, err := (OpenAIClient{HTTP: fake}).Send(ctx, openAIRequest()); err == nil || err.Kind != KindCancelled {
					t.Fatalf("stopped by the caller: got %+v", err)
				}
			})
		})
	}
}

func TestAnOpenAIRequestThatMayNotBeSentNeverLeaves(t *testing.T) {
	for name, edit := range map[string]func(*Request){
		"plain http":         func(r *Request) { r.Endpoint = "http://api.openai.com/v1/responses" },
		"another host":       func(r *Request) { r.Endpoint = "https://api.openai.com.example.invalid/v1/responses" },
		"another port":       func(r *Request) { r.Endpoint = "https://api.openai.com:8443/v1/responses" },
		"a name in the URL":  func(r *Request) { r.Endpoint = "https://user@api.openai.com/v1/responses" },
		"a fragment":         func(r *Request) { r.Endpoint = openAITestEndpoint + "#x" },
		"no key":             func(r *Request) { r.Key = "  " },
		"a structured reply": func(r *Request) { r.Format = map[string]any{"type": "json_schema"} },
	} {
		fake := wired(200, nil, 0, io.EOF)
		r := openAIRequest()
		edit(&r)
		if _, _, err := (OpenAIClient{HTTP: fake}).Send(t.Context(), r); err == nil || len(fake.Seen()) != 0 {
			t.Errorf("%s: sent %d requests, error %+v", name, len(fake.Seen()), err)
		}
	}
}

func TestOnlyAPricedOpenAIAnswerIsBookedAsSpend(t *testing.T) {
	plan := Plan{Enabled: true, MasterEnabled: true, Group: "translate", Model: "gpt-6-luna", Effort: "low", KeyFile: "key", TimeoutMS: 1000, OpenAIEnabled: true, OpenAIKeyFile: "okey"}
	for name, row := range map[string]struct {
		wire        string
		kind        Kind
		input, cost int64
	}{
		"finished": {openAIStart + openAIEnd("response.completed", "completed", "", openAIUsageJSON), "", 200, 60},
		"no usage": {openAIStart + openAIEnd("response.completed", "completed", "", ""), KindBadResponse, 0, 0},
		"cut off":  {openAIStart, KindNetwork, 0, 0},
	} {
		dir := t.TempDir()
		api, claude := newAPI(t, fakeSettings{"message_translate": plan})
		fake := wired(200, nil, 0, io.EOF, row.wire)
		api.OpenAI, api.OpenAIEndpoint = OpenAIClient{HTTP: fake}, openAITestEndpoint
		api.Spend = &SpendLog{Files: localfs.New(), Clock: api.Clock, Path: SpendPath(dir)}
		if _, err := api.Complete(t.Context(), useReq("message_translate"), Options{}); kindOf(err) != row.kind {
			t.Errorf("%s: %+v", name, err)
		}
		rows := api.Ledger.SnapshotFor(10, ProviderOpenAI)["rows"].([]any)
		if len(rows) != 1 || len(fake.Seen()) != 1 || len(claude.seen) != 0 {
			t.Errorf("%s: %d rows, %d requests", name, len(rows), len(fake.Seen()))
			continue
		}
		if r := rows[0].(map[string]any); r["input_tokens"] != uint64(row.input) || r["ok"] != (row.kind == "") {
			t.Errorf("%s: ledger %v", name, r)
		}
		since, _ := rstime.ParseRFC3339("2000-01-01T00:00:00Z")
		spent := ReadProviderSpendSince(t.Context(), localfs.New(), dir, since, ProviderOpenAI)
		if row.cost == 0 && len(spent) != 0 || row.cost != 0 && (len(spent) != 1 || spent[0].MicroUSD != row.cost) {
			t.Errorf("%s: booked %v, want %d", name, spent, row.cost)
		}
	}
}
