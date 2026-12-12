package auth

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
)

func TestWriteAuditCallerNamesTheVerifiedBotWithoutItsToken(t *testing.T) {
	rv := newResolver(t)
	var caller string
	h := Middleware(rv)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller = configcheck.HTTPCaller(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodPost, "/api/judge/collision-check", nil)
	req.Header.Set("X-AM-Bot-Id", "bot-a")
	req.Header.Set("X-AM-Bot-Token", botToken)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	if !strings.Contains(caller, "bot=bot-a(a)") || strings.Contains(caller, botToken) {
		t.Fatalf("caller = %q", caller)
	}
}

func TestWriteAuditNeverRecordsRefererCredentials(t *testing.T) {
	rv := newResolver(t)
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	h := Middleware(rv)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		configcheck.Hooks{Log: logger}.AuditWrite(r.Context(), "", config.Config{}, config.Config{})
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodPost, "/api/judge/collision-check", nil)
	req.Header.Set("X-AM-Bot-Id", "bot-a")
	req.Header.Set("X-AM-Bot-Token", botToken)
	req.Header.Set("Referer", "https://fake-user:fake-password@example.test:8443/share/fake-share?code=fake-code#fake-fragment")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d", w.Code)
	}
	got := log.String()
	if !strings.Contains(got, "referer=https://example.test:8443") {
		t.Fatalf("origin missing: %s", got)
	}
	for _, secret := range []string{"fake-user", "fake-password", "fake-share", "fake-code", "fake-fragment"} {
		if strings.Contains(got, secret) {
			t.Fatalf("referer data leaked: %s", got)
		}
	}
}
