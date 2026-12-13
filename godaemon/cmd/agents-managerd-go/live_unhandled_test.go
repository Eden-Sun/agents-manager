package main

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestLiveUpstreamAnswers502InsteadOfABare404(t *testing.T) {
	liveRejectHandler(t)
	var logs lockedBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req := httptest.NewRequest(method, "/api/not-ported/7?token=secret", nil)
		req.Header.Set("X-AM-Token", "fake-user")
		rec := httptest.NewRecorder()
		deps.Proxy(rec, req)
		want := fmt.Sprintf(`{"error":"not_handled_in_go","method":%q,"path":"/api/not-ported/7"}`, method)
		if rec.Code != http.StatusBadGateway || rec.Body.String() != want || rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s: got %d %q %q, want 502 %q", method, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String(), want)
		}
		line := "method=" + method + " path=/api/not-ported/7"
		if !strings.Contains(logs.String(), line) || strings.Contains(logs.String(), "secret") {
			t.Fatalf("%s: log %q lacks %q or leaks the query", method, logs.String(), line)
		}
	}
}

func TestUnhandledInGoWarnsOncePerRouteAMinute(t *testing.T) {
	now := time.Unix(1000, 0)
	var logged []string
	u := newUnhandledInGo()
	u.now = func() time.Time { return now }
	u.warn = func(method, path string, suppressed int) {
		logged = append(logged, fmt.Sprintf("%s %s %d", method, path, suppressed))
	}
	hit := func(method, path string) {
		rec := httptest.NewRecorder()
		u.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("%s %s: got %d", method, path, rec.Code)
		}
	}
	hit(http.MethodGet, "/api/a")
	hit(http.MethodGet, "/api/a")
	hit(http.MethodGet, "/api/a")
	hit(http.MethodPost, "/api/a")
	now = now.Add(unhandledLogEvery)
	hit(http.MethodGet, "/api/a")
	want := []string{"GET /api/a 0", "POST /api/a 0", "GET /api/a 2"}
	if fmt.Sprint(logged) != fmt.Sprint(want) {
		t.Fatalf("logged %q, want %q", logged, want)
	}
}

func TestUnhandledInGoKeepsItsLogMemoryBounded(t *testing.T) {
	now := time.Unix(1000, 0)
	u := newUnhandledInGo()
	u.now = func() time.Time { return now }
	u.warn = func(string, string, int) {}
	for i := range unhandledLogKeys * 3 {
		u.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/x/%d", i), nil))
	}
	if len(u.seen) > unhandledLogKeys {
		t.Fatalf("remembered %d routes, want at most %d", len(u.seen), unhandledLogKeys)
	}
}
