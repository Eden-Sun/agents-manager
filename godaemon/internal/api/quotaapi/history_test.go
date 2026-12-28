package quotaapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func quotaHistoryFixture(t *testing.T) http.Handler {
	t.Helper()
	_, db := testdb.Fresh(t, "")
	depstest.Live(t, deps.Deps{DB: db, UIToken: auth.Fixed("ui-token")})
	t.Cleanup(Reset)
	clock := portstest.NewFakeClock(0)
	rec := &queryRecorder{}
	err := Configure(Runtime{
		Known:    func(_ context.Context, host string) bool { return host == "local" },
		Snapshot: func(context.Context) map[string]any { return map[string]any{} },
		Snooze:   rec,
		Now:      clock.Now,
		NewTimer: clock.NewTimer,
		Hosts:    func(context.Context) []string { return []string{"local"} },
		Background: func(_ string, f func(context.Context)) {
			go f(t.Context())
		},
		HasRole: func(context.Context, string) (bool, error) { return false, nil },
		History: func(_ context.Context, identity string, since, until time.Time) (qm.History, error) {
			return qm.History{
				Identity: identity,
				Since:    since.Format(time.RFC3339),
				Until:    until.Format(time.RFC3339),
				Keys:     []string{"claude"},
				Samples:  []qm.HistorySample{{Key: "claude", Pool: "fable", FiveUsed: 3}},
				Segments: []qm.HistorySegment{{Key: "claude", Pool: "fable"}},
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return routes.Handler(http.NotFoundHandler())
}

func TestQuotaHistoryRoute(t *testing.T) {
	h := quotaHistoryFixture(t)
	code, body := quotaCall(t, h, http.MethodGet, "/api/quota/history")
	if code != http.StatusBadRequest || body["error"] != "bad_request" {
		t.Fatalf("missing identity = %d %v", code, body)
	}
	code, body = quotaCall(t, h, http.MethodGet, "/api/quota/history?identity=claude&since=nope")
	if code != http.StatusBadRequest {
		t.Fatalf("bad since = %d %v", code, body)
	}
	code, body = quotaCall(t, h, http.MethodGet, "/api/quota/history?identity=claude&since=2026-12-28T00:00:00Z")
	if code != http.StatusOK || body["identity"] != "claude" || body["segments"] == nil {
		t.Fatalf("history = %d %v", code, body)
	}
}
