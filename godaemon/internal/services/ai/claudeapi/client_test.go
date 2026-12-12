package claudeapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const testKey = "fixture-not-a-real-key"

func fakeReply(status int, header http.Header, body string) *portstest.FakeAPIHTTP {
	return &portstest.FakeAPIHTTP{Handle: func(*http.Request) (*http.Response, error) {
		if header == nil {
			header = http.Header{}
		}
		header.Set("content-type", "application/json")
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
	}}
}

func request() Request {
	return Request{
		Endpoint:  ports.DefaultClaudeAPIEndpoint,
		Key:       testKey,
		Model:     "claude-sonnet-5-5",
		Effort:    "low",
		MaxTokens: 300,
		Timeout:   time.Second,
		Prompt:    "hello",
	}
}

func clientWith(h ports.APIHTTPPort) Client {
	return Client{API: anthropic.Client{HTTP: h}}
}

const okBody = `{"model":"claude-sonnet-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":5,"output_tokens":2}}`

func TestCompleteReturnsTheFirstTextAndUsage(t *testing.T) {
	fake := fakeReply(200, nil, okBody)
	reply, err := clientWith(fake).Complete(context.Background(), request())
	if err != nil {
		t.Fatalf("Complete error = %v", err)
	}
	if reply.Text != "hi" || reply.Model != "claude-sonnet-5-5" || reply.StopReason != "end_turn" {
		t.Fatalf("reply = %+v", reply)
	}
	if reply.Usage == nil || *reply.Usage.InputTokens != 5 || *reply.Usage.OutputTokens != 2 {
		t.Fatalf("usage = %+v", reply.Usage)
	}
	seen := fake.Seen()
	if len(seen) != 1 {
		t.Fatalf("calls = %d; want 1", len(seen))
	}
	if seen[0].Header.Get("x-api-key") != testKey || seen[0].Header.Get("anthropic-version") != "2023-06-01" {
		t.Fatalf("headers = %v", seen[0].Header)
	}
	if _, ok := seen[0].Header["Anthropic-Beta"]; ok {
		t.Error("the one-shot call must not send an anthropic-beta header")
	}
	if !strings.Contains(string(seen[0].Body), `"effort":"low"`) {
		t.Errorf("body = %s; want effort low", seen[0].Body)
	}
}

func TestCompleteClassifiesFailuresWithoutLeakingTheKey(t *testing.T) {
	cases := []struct {
		name   string
		fake   *portstest.FakeAPIHTTP
		want   Kind
		status uint16
		retry  *uint64
	}{
		{"rate limited", fakeReply(429, http.Header{"Retry-After": {"7"}}, `{}`), KindRateLimited, 0, ptr(uint64(7))},
		{"auth", fakeReply(401, nil, `{"error":{"type":"authentication_error","message":"bad key `+testKey+`"}}`), KindAuth, 401, nil},
		{"forbidden", fakeReply(403, nil, `{}`), KindAuth, 403, nil},
		{"server", fakeReply(529, nil, `{}`), KindServer, 529, nil},
		{"rejected", fakeReply(400, nil, `{"error":{"type":"invalid_request_error","message":"model not found"}}`), KindRejected, 400, nil},
		{"refusal", fakeReply(200, nil, `{"model":"claude-sonnet-5-5","stop_reason":"refusal","content":[{"type":"text","text":"no"}]}`), KindBadResponse, 0, nil},
		{"empty text", fakeReply(200, nil, `{"model":"claude-sonnet-5-5","stop_reason":"max_tokens","content":[{"type":"thinking","thinking":"x"}]}`), KindBadResponse, 0, nil},
		{"not json", fakeReply(200, nil, `<html>`), KindBadResponse, 0, nil},
		{"transport", &portstest.FakeAPIHTTP{Handle: func(*http.Request) (*http.Response, error) { return nil, errors.New("reset") }}, KindNetwork, 0, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := clientWith(c.fake).Complete(context.Background(), request())
			if err == nil {
				t.Fatal("want an error")
			}
			if err.Kind != c.want || err.Status != c.status {
				t.Fatalf("error = %+v; want kind %s status %d", err, c.want, c.status)
			}
			if c.retry != nil && (err.RetryAfterSecs == nil || *err.RetryAfterSecs != *c.retry) {
				t.Fatalf("retry_after = %v; want 7", err.RetryAfterSecs)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Fatalf("error text leaked the key: %s", err.Error())
			}
		})
	}
}

func TestCompleteTimesOutAfterTheConfiguredBudget(t *testing.T) {
	fake := &portstest.FakeAPIHTTP{Handle: func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}}
	r := request()
	r.Timeout = 20 * time.Millisecond
	_, err := clientWith(fake).Complete(context.Background(), r)
	if err == nil || err.Kind != KindTimeout {
		t.Fatalf("error = %+v; want timeout", err)
	}
}

func TestCompleteSendsToTheConfiguredEndpointNotOnlyTheOfficialHost(t *testing.T) {
	const endpoint = "https://gateway.example.test/v1/messages"
	fake := fakeReply(200, nil, okBody)
	r := request()
	r.Endpoint = endpoint
	if _, err := clientWith(fake).Complete(context.Background(), r); err != nil {
		t.Fatalf("Complete error = %+v; a configured endpoint is used as written", err)
	}
	seen := fake.Seen()
	if len(seen) != 1 || seen[0].URL != endpoint {
		t.Fatalf("calls = %+v; want one call to %s", seen, endpoint)
	}
}

func TestOpenAIClientSendsOnlyToTheOfficialHTTPSHost(t *testing.T) {
	t.Parallel()
	for _, endpoint := range []string{
		"http://api.openai.com/v1/responses",
		"https://evil.example/v1/responses",
		"https://api.openai.com.evil.example/v1/responses",
		"https://user:pw@api.openai.com/v1/responses",
		"https://api.openai.com:8443/v1/responses",
		"https://api.openai.com/v1/responses#x",
		"http://127.0.0.1:9/v1/responses",
	} {
		fake := fakeReply(200, nil, okBody)
		r := request()
		r.Endpoint = endpoint
		r.Model = "gpt-6-luna"
		_, _, err := OpenAIClient{HTTP: fake}.Send(context.Background(), r)
		if err == nil {
			t.Fatalf("%s: Send returned no error", endpoint)
		}
		if seen := fake.Seen(); len(seen) != 0 {
			t.Fatalf("%s: %d request(s) sent; a non-official endpoint must send nothing", endpoint, len(seen))
		}
		if strings.Contains(err.Detail, testKey) {
			t.Fatalf("%s: the error leaks the key: %q", endpoint, err.Detail)
		}
	}
}
