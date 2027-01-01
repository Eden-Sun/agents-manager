package quotaapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestQuotaForecastIsReadByUserAndBotAndNoOneTheMatrixForbids(t *testing.T) {
	_, pool := testdb.Fresh(t, refreshBotSeed)
	depstest.Live(t, deps.Deps{DB: pool, UIToken: auth.Fixed("ui-token"), ServiceTokens: map[string]auth.Token{"svc": auth.Fixed("svc-token")}})
	t.Cleanup(Reset)
	clock := portstest.NewFakeClock(0)
	if err := Configure(Runtime{
		Known:    func(context.Context, string) bool { return true },
		Snapshot: func(context.Context) map[string]any { return map[string]any{"kinds": map[string]any{}} },
		Snooze:   &queryRecorder{}, Now: clock.Now,
		Hosts:      func(context.Context) []string { return []string{"local"} },
		Background: func(string, func(context.Context)) {},
		Forecast:   func(_ context.Context, snap map[string]any) { snap["kinds"].(map[string]any)["claude"] = "forecast" },
	}); err != nil {
		t.Fatal(err)
	}
	h := routes.Handler(http.NotFoundHandler())
	for _, c := range []struct {
		name    string
		headers map[string]string
		code    int
	}{
		{"user", map[string]string{"X-AM-Token": "ui-token"}, http.StatusOK},
		{"bot", map[string]string{"X-AM-Bot-Id": "bot-a", "X-AM-Bot-Token": "bot-token-alpha-0123456789abcdef"}, http.StatusOK},
		{"service", map[string]string{"X-AM-Service-Id": "svc", "X-AM-Service-Token": "svc-token"}, http.StatusForbidden},
		{"wrong bot token", map[string]string{"X-AM-Bot-Id": "bot-a", "X-AM-Bot-Token": "nope"}, http.StatusUnauthorized},
	} {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/quota", nil)
		for k, v := range c.headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.code || (c.code == http.StatusOK) != strings.Contains(w.Body.String(), "forecast") {
			t.Fatalf("%s = %d %s, want %d", c.name, w.Code, w.Body.String(), c.code)
		}
	}
}
