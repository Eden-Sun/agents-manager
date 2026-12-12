package anthropic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const fixtureKey = "fixture-not-a-real-key"

func request() MessagesRequest {
	return MessagesRequest{
		Transport: core.Transport{Endpoint: OfficialEndpoint, Key: fixtureKey, Timeout: 2 * time.Second, MaxResponseBytes: 64 * 1024},
		Options:   core.DefaultOptions(),
		System:    "fixture",
		Messages:  []core.Message{{Role: "user", Content: "fixture"}},
	}
}

func reply(status int, header map[string]string, body io.ReadCloser) func(*http.Request) (*http.Response, error) {
	return func(*http.Request) (*http.Response, error) {
		h := http.Header{}
		for k, v := range header {
			h.Set(k, v)
		}
		return &http.Response{StatusCode: status, Header: h, Body: body}, nil
	}
}

func textBody(s string) io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }

func message(model, text string) string {
	return `{"id":"msg","model":"` + model + `","content":[{"type":"text","text":"` + text + `"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
}

func client(handle func(*http.Request) (*http.Response, error)) (Client, *portstest.FakeAPIHTTP, *portstest.FakeClock) {
	fake := &portstest.FakeAPIHTTP{Handle: handle}
	clock := portstest.NewFakeClock(0)
	return Client{HTTP: fake, Clock: clock}, fake, clock
}

func apiError(t *testing.T, err error) core.APIError {
	t.Helper()
	var e *core.APIError
	if !errors.As(err, &e) {
		t.Fatalf("not an APIError: %v", err)
	}
	return *e
}

func ptr[T any](v T) *T { return &v }

func TestRateLimitSizeErrorsAndCancelDoNotRetryOrLeakResponseBody(t *testing.T) {
	for status, want := range map[int]core.APIError{
		429: {Code: core.CodeRateLimited, RetryAfterSecs: ptr(uint64(3))},
		401: {Code: core.CodeHTTP, Status: 401},
		302: {Code: core.CodeHTTP, Status: 302},
	} {
		c, fake, _ := client(reply(status, map[string]string{"retry-after": "3", "location": "https://elsewhere.invalid/"}, textBody(`{"secret":"must not escape"}`)))
		_, err := c.Complete(context.Background(), request(), nil)
		if got := apiError(t, err); !reflect.DeepEqual(got, want) {
			t.Fatalf("%d: %+v", status, got)
		}
		if len(fake.Seen()) != 1 {
			t.Fatalf("%d: retried or redirected", status)
		}
	}
	c, _, _ := client(reply(200, nil, textBody(message(config.APIBotModel, strings.Repeat("x", 70*1024)))))
	_, err := c.Complete(context.Background(), request(), nil)
	if apiError(t, err).Code != core.CodeTooLarge {
		t.Fatal(err)
	}
	c, _, _ = client(reply(200, map[string]string{"content-type": "text/event-stream"}, textBody(strings.Repeat(": x\n", 30000))))
	_, err = c.Complete(context.Background(), request(), nil)
	if apiError(t, err).Code != core.CodeTooLarge {
		t.Fatal(err)
	}
	c, fake, _ := client(nil)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = c.Complete(cancelled, request(), nil)
	if apiError(t, err).Code != core.CodeCancelled || len(fake.Seen()) != 0 {
		t.Fatal(err)
	}
}

func TestOnlyTheOfficialEndpointIsAccepted(t *testing.T) {
	c, fake, _ := client(reply(200, nil, textBody(message(config.APIBotModel, "ok"))))
	for _, endpoint := range []string{
		"http://api.anthropic.com/v1/messages",
		"https://api.anthropic.com:444/v1/messages",
		"https://api.anthropic.com.evil.invalid/v1/messages",
		"https://evil.invalid/v1/messages",
		"https://user@api.anthropic.com/v1/messages",
		"https://user:pw@api.anthropic.com/v1/messages",
		"https://api.anthropic.com/v1/messages#frag",
		"https://api.anthropic.com/v1/messages#",
		"http://127.0.0.1:1/v1/messages",
		"https:api.anthropic.com",
		"",
	} {
		req := request()
		req.Endpoint = endpoint
		_, err := c.Complete(context.Background(), req, nil)
		if err == nil || apiError(t, err).Code != core.CodeInvalidRequest {
			t.Fatalf("%q: %v", endpoint, err)
		}
	}
	for name, mutate := range map[string]func(*MessagesRequest){
		"blank key":   func(r *MessagesRequest) { r.Key = "  " },
		"no messages": func(r *MessagesRequest) { r.Messages = nil },
		"no timeout":  func(r *MessagesRequest) { r.Timeout = 0 },
		"zero cap":    func(r *MessagesRequest) { r.MaxResponseBytes = 0 },
		"huge cap":    func(r *MessagesRequest) { r.MaxResponseBytes = core.MaxResponseCap + 1 },
		"bad options": func(r *MessagesRequest) { r.Options.Model = "other" },
	} {
		req := request()
		mutate(&req)
		_, err := c.Complete(context.Background(), req, nil)
		if err == nil || apiError(t, err).Code != core.CodeInvalidRequest {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if len(fake.Seen()) != 0 {
		t.Fatal("rejected request was sent")
	}
}

func TestRequestHeadersAndBody(t *testing.T) {
	c, fake, _ := client(reply(200, nil, textBody(message(config.APIBotModel, "ok"))))
	req := request()
	if _, err := c.Complete(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	seen := fake.Seen()[0]
	for k, v := range map[string]string{"x-api-key": fixtureKey, "anthropic-version": "2023-06-01", "anthropic-beta": core.ThinkingBindingBeta, "content-type": "application/json"} {
		if seen.Header.Get(k) != v {
			t.Fatalf("%s=%q", k, seen.Header.Get(k))
		}
	}
	want, err := serdejson.Marshal(core.Request(req.Options, req.System, req.Messages))
	if err != nil || !bytes.Equal(seen.Body, want) || seen.Method != http.MethodPost || seen.URL != OfficialEndpoint {
		t.Fatalf("%s %s %s", seen.Method, seen.URL, seen.Body)
	}
}

type envelope struct{}

func (envelope) Options() core.Options    { return core.DefaultOptions() }
func (envelope) Messages() []core.Message { return []core.Message{{Role: "user", Content: "x"}} }
func (envelope) BetaHeader() string       { return "beta-from-envelope" }
func (envelope) Wire() []byte             { return []byte(`{"exact":"bytes"}`) }

func TestEncodedRequestSendsTheEnvelopeBytes(t *testing.T) {
	c, fake, _ := client(reply(200, nil, textBody(message(config.APIBotModel, "ok"))))
	if _, err := c.CompleteEncoded(context.Background(), request().Transport, envelope{}, nil); err != nil {
		t.Fatal(err)
	}
	seen := fake.Seen()[0]
	if string(seen.Body) != `{"exact":"bytes"}` || seen.Header.Get("anthropic-beta") != "beta-from-envelope" {
		t.Fatalf("%s", seen.Body)
	}
}

type blocking struct{ ctx context.Context }

func (b blocking) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}
func (blocking) Close() error { return nil }

func TestMalformedReplyAndUnresponsiveConnectionAreExplicitFailures(t *testing.T) {
	for _, body := range []string{`null`, `{"id":"a"}`, `{"id":"a","model":"m","content":null,"stop_reason":"s","usage":{}}`, `{"id":"a","model":"m","content":[],"stop_reason":"s"}`, message("m", "x") + "x"} {
		c, _, _ := client(reply(200, nil, textBody(body)))
		_, err := c.Complete(context.Background(), request(), nil)
		if err == nil || apiError(t, err).Code != core.CodeInvalidResponse {
			t.Fatalf("%s: %v", body, err)
		}
	}
	for _, sse := range []bool{false, true} {
		c, _, _ := client(func(r *http.Request) (*http.Response, error) {
			h := http.Header{}
			if sse {
				h.Set("content-type", "text/event-stream")
			}
			return &http.Response{StatusCode: 200, Header: h, Body: blocking{r.Context()}}, nil
		})
		req := request()
		req.Timeout = 50 * time.Millisecond
		_, err := c.Complete(context.Background(), req, nil)
		if apiError(t, err).Code != core.CodeTimeout {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(20*time.Millisecond, cancel)
		_, err = c.Complete(ctx, request(), nil)
		if apiError(t, err).Code != core.CodeCancelled {
			t.Fatal(err)
		}
		c.HTTP = &portstest.FakeAPIHTTP{Handle: reply(200, map[string]string{"content-type": "text/event-stream"}, &portstest.ChunkBody{Err: io.ErrUnexpectedEOF})}
		_, err = c.Complete(context.Background(), request(), nil)
		if apiError(t, err).Code != core.CodeTransportUnknown {
			t.Fatal(err)
		}
	}
}

func TestTransportFailureDoesNotCarryTheKey(t *testing.T) {
	c, _, _ := client(func(*http.Request) (*http.Response, error) { return nil, errors.New("boom " + fixtureKey) })
	_, err := c.Complete(context.Background(), request(), nil)
	if apiError(t, err).Code != core.CodeTransportUnknown || strings.Contains(err.Error(), fixtureKey) {
		t.Fatal(err)
	}
}

func TestFableRequestsUseTheSelectedModelAndReturnTheResponseModel(t *testing.T) {
	models := []string{config.APIBotFableModel, config.APIBotModel}
	var n int
	c, fake, _ := client(func(*http.Request) (*http.Response, error) {
		model := models[n]
		n++
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: textBody(message(model, "fixture"))}, nil
	})
	req := request()
	req.Options.Model = config.APIBotFableModel
	for _, want := range models {
		r, err := c.Complete(context.Background(), req, nil)
		if err != nil || r.Model != want {
			t.Fatal(r.Model, err)
		}
	}
	for _, seen := range fake.Seen() {
		body, err := serdejson.DecodeAny(string(seen.Body))
		if err != nil {
			t.Fatal(err)
		}
		m := body.(map[string]any)
		if m["model"] != config.APIBotFableModel || blockType(m["thinking"]) != "adaptive" || m["stream"] != true {
			t.Fatalf("%s", seen.Body)
		}
	}
}

func TestHTTP400CarriesTypeMessageAndRequestID(t *testing.T) {
	c, _, _ := client(reply(400, map[string]string{"request-id": "req_test_400_xyz"}, textBody(`{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long"}}`)))
	_, err := c.Complete(context.Background(), request(), nil)
	want := core.APIError{Code: core.CodeHTTP, Status: 400, Kind: ptr("invalid_request_error"), Message: ptr("prompt is too long"), RequestID: ptr("req_test_400_xyz")}
	if got := apiError(t, err); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestHTTPNonJSONBodyFallsBackToStatusOnly(t *testing.T) {
	c, _, _ := client(reply(502, nil, textBody("<html><h1>Bad Gateway</h1></html>")))
	_, err := c.Complete(context.Background(), request(), nil)
	if got := apiError(t, err); !reflect.DeepEqual(got, core.APIError{Code: core.CodeHTTP, Status: 502}) {
		t.Fatalf("%+v", got)
	}
}

func TestHTTPErrorTruncatesLongMessageAndMasksSecrets(t *testing.T) {
	body := `{"type":"error","error":{"type":"invalid_request_error","message":"Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.doNotLeakThisJwt ` + strings.Repeat("a ", 400) + `"}}`
	c, _, _ := client(reply(400, map[string]string{"request-id": "req_long_abc"}, textBody(body)))
	_, err := c.Complete(context.Background(), request(), nil)
	got := apiError(t, err)
	if got.Status != 400 || *got.RequestID != "req_long_abc" || utf8.RuneCountInString(*got.Message) != 500 {
		t.Fatalf("%+v", got)
	}
	if strings.Contains(*got.Message, "eyJhbGciOiJIUzI1NiJ9") || !strings.Contains(*got.Message, judge.Redacted) {
		t.Fatal(*got.Message)
	}
}

func TestCreditBalanceTooLowIsItsOwnKind(t *testing.T) {
	body := `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API. Please go to Console accounts page to add credits"}}`
	c, _, _ := client(reply(400, nil, textBody(body)))
	_, err := c.Complete(context.Background(), request(), nil)
	got := apiError(t, err)
	if got.Kind == nil || *got.Kind != "credit_balance_too_low" {
		t.Fatalf("kind = %+v, want credit_balance_too_low", got.Kind)
	}
}

func TestEchoedKeyNeverReachesErrorsOrLogs(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	const key = "plainwordkey"
	echo := `{"type":"error","error":{"type":"` + key + `","message":"bad key ` + key + ` given"}}`
	req := request()
	req.Key = key
	for _, handle := range []func(*http.Request) (*http.Response, error){
		reply(401, map[string]string{"request-id": key}, textBody(echo)),
		reply(200, map[string]string{"content-type": "text/event-stream"}, textBody("data: "+echo+"\n\n")),
	} {
		c, _, _ := client(handle)
		_, err := c.Complete(context.Background(), req, nil)
		e := apiError(t, err)
		if text := fmt.Sprintf("%v %s %s", err, *e.Kind, *e.Message); strings.Contains(text, key) {
			t.Fatal(text)
		}
	}
	if logs.Len() == 0 || strings.Contains(logs.String(), key) {
		t.Fatal(logs.String())
	}
	if text := fmt.Sprintf("%v %+v %#v", req.Transport, req.Transport, req.Transport); strings.Contains(text, key) {
		t.Fatal(text)
	}
}

func sseBody(reason string) []byte {
	return sse(start(),
		blockStart("0", emptyText), blockDelta("0", `{"type":"text_delta","text":"先看一下目錄，再執行。"}`), blockStop("0"),
		blockStart("1", toolBlock), blockDelta("1", `{"type":"input_json_delta","partial_json":"{\"command\":\"ls -la /tmp\"}"}`), blockStop("1"),
		messageDelta(reason, "20"), stop())
}

func TestStreamedResponseEqualsTheNonstreamingResponse(t *testing.T) {
	c, _, _ := client(reply(200, map[string]string{"content-type": " Text/Event-Stream; charset=utf-8"}, &portstest.ChunkBody{Chunks: split(sseBody("tool_use"), 7)}))
	got, err := c.Complete(context.Background(), request(), nil)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON(t, got.Content, `[{"type":"text","text":"先看一下目錄，再執行。"},{"type":"tool_use","id":"toolu_1","name":"bash","input":{"command":"ls -la /tmp"}}]`)
	encoded, err := serdejson.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	c, _, _ = client(reply(200, nil, textBody(string(encoded))))
	plain, err := c.Complete(context.Background(), request(), nil)
	if err != nil || !reflect.DeepEqual(plain, got) {
		t.Fatalf("%v %v %v", plain, got, err)
	}
}

func TestMidStreamErrorEventIsStreamAbortedNotAnHTTPStatus(t *testing.T) {
	full := string(sseBody("end_turn"))
	for _, kind := range []string{"overloaded_error", "rate_limit_error"} {
		body := full[:strings.Index(full, "event: message_delta")] + "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"" + kind + "\",\"message\":\"Overloaded\"}}\n\n"
		c, _, _ := client(reply(200, map[string]string{"content-type": "text/event-stream"}, textBody(body)))
		_, err := c.Complete(context.Background(), request(), nil)
		want := core.APIError{Code: core.CodeStreamAborted, Kind: ptr(kind), Message: ptr("Overloaded")}
		got := apiError(t, err)
		if !reflect.DeepEqual(got, want) || DefinitiveRejection(&got) {
			t.Fatalf("%+v", got)
		}
	}
}

func TestTruncatedStreamIsInvalidAndProgressIsThrottled(t *testing.T) {
	full := sseBody("end_turn")
	cut := bytes.Index(full, []byte("event: message_stop"))
	var clock *portstest.FakeClock
	body := &portstest.ChunkBody{Chunks: [][]byte{full[:cut/2], full[cut/2 : cut], []byte(": tail\n")}}
	body.Before = func(i int) {
		if i == 1 {
			clock.Advance(1200 * time.Millisecond)
		}
	}
	c, _, fakeClock := client(reply(200, map[string]string{"content-type": "text/event-stream"}, body))
	clock = fakeClock
	var reports []core.StreamProgress
	_, err := c.Complete(context.Background(), request(), func(p core.StreamProgress) { reports = append(reports, p) })
	if apiError(t, err).Code != core.CodeInvalidResponse {
		t.Fatal(err)
	}
	if len(reports) != 1 || !strings.Contains(reports[0].TextTail, "先看") {
		t.Fatalf("%v", reports)
	}
}

func TestLiveTransportNeverFollowsRedirects(t *testing.T) {
	var followed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Add(1) }))
	defer target.Close()
	for _, status := range []int{301, 302, 303, 307, 308} {
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, status)
		}))
		port := core.NewLiveHTTP()
		req, err := http.NewRequest(http.MethodPost, origin.URL, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("x-api-key", fixtureKey)
		res, err := port.RoundTrip(req)
		if err != nil || res.StatusCode != status || port.PortMode() != ports.ModeLive {
			t.Fatal(res, err)
		}
		_ = res.Body.Close()
		origin.Close()
	}
	if followed.Load() != 0 {
		t.Fatal("redirect was followed")
	}
}
