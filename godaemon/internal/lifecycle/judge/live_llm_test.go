package judge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const fakeJudgeKey = "FAKE_JUDGE_SECRET_FOR_TESTS"

type liveJudgeKeyReader struct{ err error }

func (r liveJudgeKeyReader) ReadKey(_ context.Context, path string) (string, error) {
	if path != "/fake/judge-key" {
		return "", errors.New("test key file does not match")
	}
	return fakeJudgeKey, r.err
}

type liveJudgeRoundTrip func(*http.Request) (*http.Response, error)

func (liveJudgeRoundTrip) PortMode() ports.Mode { return ports.ModeLive }

func (f liveJudgeRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func fakeLiveJudge(transport ports.APIHTTPPort) LiveLLM {
	return fakeLiveJudgeAt("https://judge.example.test/v1/systemone", transport)
}

func fakeLiveJudgeAt(endpoint string, transport ports.APIHTTPPort) LiveLLM {
	c := ports.DefaultJudgeConfig()
	c.Endpoint = endpoint
	c.KeyFile = "/fake/judge-key"
	c.TimeoutMS = 5000
	return LiveLLM{Config: portstest.NewFakeConfigReader(ports.ConfigSnapshot{Judge: c}), Keys: liveJudgeKeyReader{}, HTTP: transport}
}

func judgeResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestLiveJudgeUsesTheConfiguredTimeoutAndMakesOneRequest(t *testing.T) {
	calls := 0
	live := fakeLiveJudge(liveJudgeRoundTrip(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		calls++
		deadline, ok := r.Context().Deadline()
		if !ok || time.Until(deadline) > 5*time.Second || time.Until(deadline) <= 0 {
			t.Fatal("the transport must inherit the configured request deadline")
		}
		if r.URL.Host != "judge.example.test" || r.Method != http.MethodPost ||
			r.Header.Get("Authorization") != "Bearer "+fakeJudgeKey || r.Header.Get("Content-Type") != "application/json" {
			t.Fatal("wrong judge request")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != `{"model":"test-model"}` {
			t.Fatal("wrong judge body", err)
		}
		return judgeResponse(http.StatusOK, `{"answers":{}}`), nil
	}))
	got, err := live.Evaluate(context.Background(), ports.JudgeRequest{Body: []byte(`{"model":"test-model"}`)})
	if err != nil || string(got.Body) != `{"answers":{}}` || calls != 1 {
		t.Fatal("one successful request expected", calls, err)
	}
}

func TestLiveJudgeErrorsDoNotLeakCredentialsOrRetry(t *testing.T) {
	for _, tc := range []struct {
		name         string
		response     *http.Response
		transportErr error
	}{
		{"unavailable", nil, errors.New(fakeJudgeKey)},
		{"rate limited", judgeResponse(http.StatusTooManyRequests, fakeJudgeKey), nil},
		{"upstream failure", judgeResponse(http.StatusInternalServerError, fakeJudgeKey), nil},
		{"invalid JSON", judgeResponse(http.StatusOK, fakeJudgeKey), nil},
		{"response too large", judgeResponse(http.StatusOK, `{"value":"`+strings.Repeat("x", maxJudgeReplyBytes)+`"}`), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			live := fakeLiveJudge(liveJudgeRoundTrip(func(r *http.Request) (*http.Response, error) {
				r.Body.Close()
				calls++
				return tc.response, tc.transportErr
			}))
			got, err := live.Evaluate(context.Background(), ports.JudgeRequest{Body: []byte("{}")})
			if err == nil || len(got.Body) != 0 || calls != 1 || strings.Contains(err.Error(), fakeJudgeKey) {
				t.Fatal("judge failure must be bounded, redacted, and attempted once", calls, err != nil)
			}
		})
	}
	live := fakeLiveJudge(liveJudgeRoundTrip(func(*http.Request) (*http.Response, error) {
		t.Fatal("an unreadable key must block the HTTP request")
		return nil, nil
	}))
	live.Keys = liveJudgeKeyReader{err: errors.New(fakeJudgeKey)}
	if _, err := live.Evaluate(context.Background(), ports.JudgeRequest{Body: []byte("{}")}); err == nil || strings.Contains(err.Error(), fakeJudgeKey) {
		t.Fatal("key read errors must be redacted")
	}
}

func TestLiveJudgeDoesNotForwardAuthorizationOnRedirect(t *testing.T) {
	calls := 0
	live := fakeLiveJudge(liveJudgeRoundTrip(func(r *http.Request) (*http.Response, error) {
		r.Body.Close()
		calls++
		if calls > 1 {
			return judgeResponse(http.StatusOK, "{}"), nil
		}
		resp := judgeResponse(http.StatusTemporaryRedirect, fakeJudgeKey)
		resp.Header.Set("Location", "https://redirect.example.test/")
		return resp, nil
	}))
	if _, err := live.Evaluate(context.Background(), ports.JudgeRequest{Body: []byte("{}")}); err == nil || calls != 1 {
		t.Fatal("an upstream redirect must stop the request", calls, err)
	}
}

func TestLiveJudgeLeavesIndependentRequestsConcurrent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	live := fakeLiveJudge(liveJudgeRoundTrip(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		entered <- struct{}{}
		select {
		case <-release:
			return judgeResponse(http.StatusOK, "{}"), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}))
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if _, err := live.Evaluate(ctx, ports.JudgeRequest{Body: []byte("{}")}); err != nil {
				t.Error(err)
			}
		})
	}
	n := 0
	for n < 2 {
		select {
		case <-entered:
			n++
		case <-ctx.Done():
			close(release)
			wg.Wait()
			t.Fatal("the judge transport serialized the requests")
		}
	}
	close(release)
	wg.Wait()
}

func TestLiveJudgeAcceptsHTTPSAndLoopbackHTTP(t *testing.T) {
	for _, endpoint := range []string{
		"https://judge.example.test/v1/systemone",
		"http://localhost:8765/v1/systemone",
		"http://LOCALHOST:8765/v1/systemone",
		"http://127.0.0.42:8765/v1/systemone",
		"http://[::1]:8765/v1/systemone",
	} {
		t.Run(endpoint, func(t *testing.T) {
			calls := 0
			live := fakeLiveJudgeAt(endpoint, liveJudgeRoundTrip(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				calls++
				if r.URL.String() != strings.Replace(endpoint, "LOCALHOST", "localhost", 1) || r.Header.Get("Authorization") != "Bearer "+fakeJudgeKey {
					t.Fatal("wrong judge request")
				}
				return judgeResponse(http.StatusOK, "{}"), nil
			}))
			if _, err := live.Evaluate(t.Context(), ports.JudgeRequest{Body: []byte("{}")}); err != nil || calls != 1 {
				t.Fatalf("want one successful request, got %d, err=%v", calls, err)
			}
		})
	}
}

func TestLiveJudgeRejectsNonLoopbackHTTPBeforeSendingCredentials(t *testing.T) {
	for _, tc := range []struct{ name, host string }{
		{"hostname", "judge.example.test"},
		{"IPv4", "192.0.2.10"},
		{"IPv6", "[2001:db8::1]"},
		{"unspecified", "0.0.0.0"},
		{"misleading localhost prefix", "localhost.example.test"},
		{"localhost with trailing dot", "localhost."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := "http://" + tc.host + "/v1/systemone?secret=" + fakeJudgeKey
			calls := 0
			live := fakeLiveJudgeAt(endpoint, liveJudgeRoundTrip(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				calls++
				return judgeResponse(http.StatusOK, "{}"), nil
			}))
			got, err := live.Evaluate(t.Context(), ports.JudgeRequest{Body: []byte("{}")})
			if calls != 0 || len(got.Body) != 0 {
				t.Fatalf("a rejected endpoint must not reach the transport: calls=%d", calls)
			}
			if err == nil || strings.Contains(err.Error(), fakeJudgeKey) || strings.Contains(err.Error(), tc.host) {
				t.Fatal("the endpoint must be rejected without revealing credentials or the endpoint")
			}
			var pe *ports.PortError
			if !errors.As(err, &pe) || pe.Kind != ports.PortInvalidInput {
				t.Fatalf("want invalid input, got %T", err)
			}
		})
	}
}
