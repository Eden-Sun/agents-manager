package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
