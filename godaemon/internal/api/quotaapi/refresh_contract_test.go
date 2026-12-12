package quotaapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func quotaRefreshFixture(t *testing.T) (http.Handler, *atomic.Int32) {
	t.Helper()
	_, db := testdb.Fresh(t, `
INSERT INTO projects (id,path,label,host,created_at) VALUES ('p','/tmp/p','p','local','2026-01-01T00:00:00Z');
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('plain','p','plain','claude','plain-token','2026-01-01T00:00:00Z'),('role','p','role','claude','role-token','2026-01-01T00:00:00Z');
INSERT INTO supervisors (id,bot_id,project_id,created_at,updated_at) VALUES ('AGM','role','p','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z');`)
	t.Setenv(deps.P2GroupsEnv, "misc-reads")
	deps.Configure(deps.Deps{DB: db, UIToken: auth.Fixed("ui-token"), Standalone: true, Upstream: http.NotFoundHandler()})
	t.Cleanup(deps.Reset)
	t.Cleanup(Reset)
	calls := &atomic.Int32{}
	err := Configure(Runtime{
		Known:    func(_ context.Context, host string) bool { return host == "local" },
		Snapshot: func(context.Context) map[string]any { return map[string]any{} },
		Snooze:   noSnooze{}, Now: func() time.Time { return time.Unix(0, 0) },
		Hosts:      func(context.Context) []string { return []string{"local"} },
		Background: func(_ string, f func(context.Context)) { go f(t.Context()) },
		Refreshers: []Refresher{{Kind: "claude", Run: func(context.Context, string) (bool, error) { calls.Add(1); return true, nil }}},
		Probe: func(context.Context, string, *string) (string, qm.Quota, error) {
			t.Error("unexpected direct probe")
			return "", qm.Quota{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return routes.Handler(http.NotFoundHandler()), calls
}

func TestQuotaRefreshPermitsOnlyTheUserAndAGMRole(t *testing.T) {
	h, calls := quotaRefreshFixture(t)
	for _, tc := range []struct {
		bot, token string
		status     int
		count      int32
	}{
		{"plain", "plain-token", http.StatusForbidden, 0},
		{"role", "role-token", http.StatusOK, 1},
		{"", "ui-token", http.StatusOK, 2},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/quota?refresh=1", nil)
		if tc.bot == "" {
			r.Header.Set("X-AM-Token", tc.token)
		} else {
			r.Header.Set("X-AM-Bot-Id", tc.bot)
			r.Header.Set("X-AM-Bot-Token", tc.token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status || calls.Load() != tc.count {
			t.Errorf("%s status=%d body=%s calls=%d", tc.bot, w.Code, w.Body.String(), calls.Load())
		}
		if tc.status == http.StatusForbidden && !strings.Contains(w.Body.String(), `"reason":"user_only"`) {
			t.Errorf("unexpected refusal %s", w.Body.String())
		}
	}
}

func TestQuotaRefreshRejectsAnUnknownHostBeforeProbing(t *testing.T) {
	h, calls := quotaRefreshFixture(t)
	r := httptest.NewRequest(http.MethodGet, "/api/quota?refresh=1&host=unknown", nil)
	r.Header.Set("X-AM-Token", "ui-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"what":"host"`) || calls.Load() != 0 {
		t.Fatalf("status=%d body=%s calls=%d", w.Code, w.Body.String(), calls.Load())
	}
}
