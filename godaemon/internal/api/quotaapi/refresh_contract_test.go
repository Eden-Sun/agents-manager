package quotaapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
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
	clock := portstest.NewFakeClock(0)
	err := Configure(Runtime{
		Known:    func(_ context.Context, host string) bool { return host == "local" },
		Snapshot: func(context.Context) map[string]any { return map[string]any{} },
		Snooze:   noSnooze{}, Now: clock.Now, NewTimer: clock.NewTimer,
		Hosts:      func(context.Context) []string { return []string{"local"} },
		Background: func(_ string, f func(context.Context)) { go f(t.Context()) },
		HasRole: func(ctx context.Context, bot string) (bool, error) {
			var n int
			err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM supervisors WHERE bot_id = ?", bot).Scan(&n)
			return n > 0, err
		},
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

func TestQuotaRefreshRequiresTimer(t *testing.T) {
	quotaRefreshFixture(t)
	rt := *current.Load()
	rt.NewTimer = nil
	if Configure(rt) == nil {
		t.Fatal("accepted refreshers without a timer")
	}
}

func TestQuotaRefreshRequiresRoleLookup(t *testing.T) {
	quotaRefreshFixture(t)
	rt := *current.Load()
	rt.HasRole = nil
	if Configure(rt) == nil {
		t.Fatal("accepted refreshers without a role lookup")
	}
}

func TestQuotaRefreshHTTPWait(t *testing.T) {
	for _, mode := range []string{"early", "pending", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			h, _ := quotaRefreshFixture(t)
			clock := portstest.NewFakeClock(0)
			rt := *current.Load()
			armed := make(chan time.Duration, 1)
			rt.NewTimer = func(d time.Duration) ports.Timer {
				timer := clock.NewTimer(d)
				armed <- d
				return timer
			}
			started := make(chan struct{})
			release := make(chan struct{})
			finished := make(chan error, 1)
			rt.Refreshers = []Refresher{{Kind: "claude", Run: func(ctx context.Context, host string) (bool, error) {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
				}
				finished <- ctx.Err()
				return true, nil
			}}}
			if err := Configure(rt); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/quota?refresh=1&host=local", nil)
			r.Header.Set("X-AM-Token", "ui-token")
			w := httptest.NewRecorder()
			returned := make(chan struct{})
			go func() {
				h.ServeHTTP(w, r)
				close(returned)
			}()
			timeout := time.After(3 * time.Second)
			select {
			case d := <-armed:
				if d != 20*time.Second {
					t.Fatalf("HTTP wait = %s", d)
				}
			case <-timeout:
				t.Fatal("HTTP timer was not armed")
			}
			select {
			case <-started:
			case <-timeout:
				t.Fatal("refresh did not start")
			}
			clock.Advance(20*time.Second - time.Nanosecond)
			select {
			case <-returned:
				t.Fatal("returned before the deadline")
			default:
			}
			want := "pending"
			if mode == "early" {
				want = ""
				close(release)
			} else {
				if mode == "disconnect" {
					cancel()
				}
				clock.Advance(time.Nanosecond)
			}
			select {
			case <-returned:
			case <-timeout:
				t.Fatal("HTTP handler did not return")
			}
			if w.Code != http.StatusOK || w.Header().Get("x-am-quota-refresh") != want || clock.Waiters() != 0 {
				t.Fatalf("status=%d headers=%v timers=%d", w.Code, w.Header(), clock.Waiters())
			}
			if mode != "early" {
				cancel()
				select {
				case err := <-finished:
					t.Fatalf("refresh ended before release: %v", err)
				default:
				}
				close(release)
			}
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-timeout:
				t.Fatal("background refresh did not finish")
			}
		})
	}
}

func TestQuotaRefreshSharesClaudePollBackoff(t *testing.T) {
	h, _ := quotaRefreshFixture(t)
	clock := portstest.NewFakeClock(0)
	store := qm.NewStore(t.TempDir(), nil, nil, nil, nil)
	var probes atomic.Int32
	d := rq.ClaudeDeps{
		Fence: func(context.Context, string) (*ports.HostFence, error) {
			return &ports.HostFence{HostID: "local", Generation: 1}, nil
		},
		IsCurrent: func(context.Context, ports.HostFence) bool { return true },
		Home:      func(context.Context, ports.HostFence) (string, error) { return "/home/test", nil },
		Tools:     tools.NewCache(),
		Detect: func(context.Context, string) error {
			probes.Add(1)
			return errors.New("probe unavailable")
		},
		Identities:     func(context.Context, string) []tools.Identity { return nil },
		Live:           func(context.Context, string) map[string]struct{} { return nil },
		Disabled:       func(context.Context, string) []string { return nil },
		UnnamedRunning: func(context.Context, string) bool { return false },
		RefreshIfDue:   func(context.Context, string) {},
		QuotaCfg:       func(context.Context) config.QuotaCfg { return config.QuotaCfg{} },
		Store:          store, Rules: store, Locks: rq.NewHostProbeLocks(), State: rq.NewClaudeProbeState(clock.Now),
	}
	rt := *current.Load()
	rt.NewTimer = clock.NewTimer
	rt.Refreshers = []Refresher{{Kind: "claude", Run: d.RefreshClaude}}
	if err := Configure(rt); err != nil {
		t.Fatal(err)
	}
	manual := func() {
		r := httptest.NewRequest(http.MethodGet, "/api/quota?refresh=1", nil)
		r.Header.Set("X-AM-Token", "ui-token")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK || w.Header().Get("x-am-quota-refresh") != "" {
			t.Fatalf("status=%d headers=%v", w.Code, w.Header())
		}
	}
	manual()
	if probes.Load() != 1 {
		t.Fatalf("manual refresh: %d probes", probes.Load())
	}
	d.PollOnce(t.Context(), []string{"local"})
	if probes.Load() != 1 {
		t.Fatalf("after manual and poll: %d probes", probes.Load())
	}
	clock.Advance(rq.ClaudeRetryAfterFailure)
	d.PollOnce(t.Context(), []string{"local"})
	if probes.Load() != 2 {
		t.Fatalf("poll after cooldown: %d probes", probes.Load())
	}
	manual()
	if probes.Load() != 2 {
		t.Fatalf("after poll and manual: %d probes", probes.Load())
	}
}
