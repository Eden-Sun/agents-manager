package releasetriagecheck

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPRetryBacksOffAndSucceedsOnTransient5xx(t *testing.T) {
	h := newFakeHTTP(map[string]route{"https://fake.invalid/releases": {statuses: []int{504, 200}, body: "ok response"}})
	resp, err := sendGetWithRetry(h, "https://fake.invalid/releases", "releases", false, []time.Duration{time.Millisecond, time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.Status != 200 || string(b) != "ok response" {
		t.Fatalf("status %d body %q", resp.Status, b)
	}
	if h.calls["https://fake.invalid/releases"] != 2 {
		t.Fatalf("calls = %d, want 2（第 1 次 504、第 2 次重試成功）", h.calls["https://fake.invalid/releases"])
	}
}

func TestHTTPRetryExhaustsAndFailsOnPersistent5xx(t *testing.T) {
	h := newFakeHTTP(map[string]route{"https://fake.invalid/releases": {statuses: []int{504, 504, 504}, body: "gateway timeout"}})
	_, err := sendGetWithRetry(h, "https://fake.invalid/releases", "releases", false, []time.Duration{time.Millisecond, time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "HTTP 504") {
		t.Fatalf("err = %v", err)
	}
	if h.calls["https://fake.invalid/releases"] != 3 {
		t.Fatalf("calls = %d, want 3（初試加重試 2 次）", h.calls["https://fake.invalid/releases"])
	}
}

func TestHTTPRetryOnTimeoutOrConnectFailureThenGivesUp(t *testing.T) {
	c := &flakyHTTP{err: ErrRetryable}
	_, err := sendGetWithRetry(c, "https://fake.invalid/x", "x", false, []time.Duration{time.Millisecond, time.Millisecond})
	if err == nil || !errors.Is(err, ErrRetryable) {
		t.Fatalf("err = %v", err)
	}
	if c.calls != 3 {
		t.Fatalf("calls = %d, want 3", c.calls)
	}
	c = &flakyHTTP{err: errors.New("bad url")}
	if _, err := sendGetWithRetry(c, "https://fake.invalid/x", "x", false, []time.Duration{time.Millisecond}); err == nil || c.calls != 1 {
		t.Fatalf("non-transport error must not retry: calls=%d err=%v", c.calls, err)
	}
}

type flakyHTTP struct {
	err   error
	calls int
}

func (f *flakyHTTP) Get(string, bool) (Response, error) {
	f.calls++
	return Response{}, f.err
}

func TestNetHTTPPinnedClientDoesNotFollowRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/end", http.StatusFound)
			return
		}
		io.WriteString(w, "landed")
	}))
	defer srv.Close()
	c := newNetHTTP()
	pinned, err := c.Get(srv.URL+"/start", true)
	if err != nil {
		t.Fatal(err)
	}
	pinned.Body.Close()
	if pinned.Status != http.StatusFound {
		t.Fatalf("pinned status = %d, want 302", pinned.Status)
	}
	follow, err := c.Get(srv.URL+"/start", false)
	if err != nil {
		t.Fatal(err)
	}
	defer follow.Body.Close()
	b, _ := io.ReadAll(follow.Body)
	if follow.Status != 200 || string(b) != "landed" {
		t.Fatalf("follow status %d body %q", follow.Status, b)
	}
}
