package quotaapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestQuotaReadCarriesTheForecastAlikeForUserAndBot(t *testing.T) {
	h, rec := quotaQueryFixture(t)
	clock := portstest.NewFakeClock(0)
	rt := *current.Load()
	rt.Snooze, rt.Now = rec, clock.Now
	rt.Snapshot = func(context.Context) map[string]any { return map[string]any{"kinds": map[string]any{}} }
	rt.Forecast = func(_ context.Context, snap map[string]any) { snap["kinds"].(map[string]any)["claude"] = "forecast" }
	if err := Configure(rt); err != nil {
		t.Fatal(err)
	}
	code, body := quotaCall(t, h, http.MethodGet, "/api/quota")
	if code != http.StatusOK || body["kinds"].(map[string]any)["claude"] != "forecast" {
		t.Fatalf("user read = %d %v", code, body)
	}
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/quota", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code == http.StatusOK {
		t.Fatalf("a request with no credentials reads the quota: %s", w.Body.String())
	}
}
