package quotaapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const refreshBotSeed = `
INSERT INTO projects (id, path, label, created_at) VALUES ('pa', '/tmp/pa', 'A', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bot-a', 'pa', 'a', 'claude', 'bot-token-alpha-0123456789abcdef', '2026-01-01T00:00:00Z');
`

func TestQuotaRefreshChecksThePrincipalInsideTheHandler(t *testing.T) {
	_, pool := testdb.Fresh(t, refreshBotSeed)
	deps.Configure(deps.Deps{DB: pool, UIToken: auth.Fixed("ui-token"), Standalone: true, Live: true, Upstream: http.NotFoundHandler()})
	t.Cleanup(deps.Reset)
	t.Cleanup(Reset)
	clock := portstest.NewFakeClock(0)
	rec := &queryRecorder{}
	role, roleErr := false, error(nil)
	rt := Runtime{
		Known:    func(context.Context, string) bool { return true },
		Snapshot: func(context.Context) map[string]any { return map[string]any{"kinds": map[string]any{}} },
		Snooze:   rec, Now: clock.Now, NewTimer: clock.NewTimer,
		Hosts:      func(context.Context) []string { return []string{"local"} },
		Background: func(_ string, f func(context.Context)) { f(t.Context()) },
		HasRole:    func(context.Context, string) (bool, error) { return role, roleErr },
		Refreshers: []Refresher{{Kind: "claude", Run: func(_ context.Context, host string) (bool, error) {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.refresh = append(rec.refresh, host)
			return true, nil
		}}},
	}
	as := func(headers map[string]string) context.Context {
		var got context.Context
		h := auth.Middleware(auth.Resolver{DB: pool, UIToken: auth.Fixed("ui-token")})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = r.Context()
		}))
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/quota", nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		if got == nil {
			t.Fatalf("principal %v was not admitted to a plain quota read", headers)
		}
		return got
	}
	bot := as(map[string]string{"X-AM-Bot-Id": "bot-a", "X-AM-Bot-Token": "bot-token-alpha-0123456789abcdef"})
	user := as(map[string]string{"X-AM-Token": "ui-token"})
	get := func(ctx context.Context, target string) int {
		if err := Configure(rt); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		serve(always, getQuota).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+target, nil).WithContext(ctx))
		return w.Code
	}

	if code := get(bot, "/api/quota?refresh=0&refresh=1"); code != http.StatusForbidden {
		t.Fatalf("bot without a role refresh = %d, want 403", code)
	}
	if code := get(context.Background(), "/api/quota?refresh=1"); code != http.StatusForbidden {
		t.Fatalf("refresh without a principal = %d, want 403", code)
	}
	if got := rec.seen(&rec.refresh); len(got) != 0 {
		t.Fatalf("a refused refresh still probed %q", got)
	}
	if code := get(bot, "/api/quota"); code != http.StatusOK {
		t.Fatalf("bot plain read = %d, want 200", code)
	}
	roleErr = errors.New("role lookup failed")
	if code := get(bot, "/api/quota?refresh=1"); code != http.StatusBadGateway {
		t.Fatalf("bot refresh when the role lookup fails = %d, want 502", code)
	}
	role, roleErr = true, nil
	if code := get(bot, "/api/quota?refresh=1"); code != http.StatusOK {
		t.Fatalf("role bot refresh = %d, want 200", code)
	}
	if code := get(user, "/api/quota?refresh=1"); code != http.StatusOK {
		t.Fatalf("user refresh = %d, want 200", code)
	}
	if got := rec.seen(&rec.refresh); len(got) != 2 {
		t.Fatalf("allowed refreshes probed %q, want two rounds", got)
	}
}
