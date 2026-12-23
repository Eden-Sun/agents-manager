package quotaapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type queryRecorder struct {
	mu       sync.Mutex
	refresh  []string
	probes   []string
	accounts []string
	cleared  []string
}

func (q *queryRecorder) Annotate(context.Context, map[string]any, time.Time) {}
func (q *queryRecorder) Set(context.Context, string, time.Time, time.Time) (string, error) {
	return "", nil
}
func (q *queryRecorder) Clear(_ context.Context, key string, _ time.Time) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.cleared = append(q.cleared, key)
	return true, nil
}

func (q *queryRecorder) seen(list *[]string) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(*list)
}

func quotaQueryFixture(t *testing.T) (http.Handler, *queryRecorder) {
	t.Helper()
	_, db := testdb.Fresh(t, "")
	deps.Configure(deps.Deps{DB: db, UIToken: auth.Fixed("ui-token"), Standalone: true, Live: true, Upstream: http.NotFoundHandler()})
	t.Cleanup(deps.Reset)
	t.Cleanup(Reset)
	rec := &queryRecorder{}
	clock := portstest.NewFakeClock(0)
	known := func(_ context.Context, host string) bool { return host == "local" || host == "gpu" }
	err := Configure(Runtime{
		Known:    known,
		Snapshot: func(context.Context) map[string]any { return map[string]any{"kinds": map[string]any{}} },
		Snooze:   rec, Now: clock.Now, NewTimer: clock.NewTimer,
		Hosts:      func(context.Context) []string { return []string{"local"} },
		Background: func(_ string, f func(context.Context)) { go f(t.Context()) },
		HasRole:    func(context.Context, string) (bool, error) { return false, nil },
		Refreshers: []Refresher{{Kind: "claude", Run: func(_ context.Context, host string) (bool, error) {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.refresh = append(rec.refresh, host)
			return true, nil
		}}},
		Probe: func(_ context.Context, host string, account *string) (string, qm.Quota, error) {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.probes = append(rec.probes, host)
			if account != nil {
				rec.accounts = append(rec.accounts, *account)
			}
			return "claude", qm.Quota{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return routes.Handler(http.NotFoundHandler()), rec
}

func quotaCall(t *testing.T, h http.Handler, method, target string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1"+target, nil)
	r.Header.Set("X-AM-Token", "ui-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s %s: %d %q is not JSON", method, target, w.Code, w.Body.String())
	}
	return w.Code, body
}

func TestQuotaReadTakesTheLastOfARepeatedQueryKeyInsteadOfLeavingItToRust(t *testing.T) {
	h, rec := quotaQueryFixture(t)
	for _, target := range []string{
		"/api/quota?refresh=0&refresh=1&host=nowhere&host=gpu",
		"/api/quota?refresh=1&host=%FF&host=gpu",
	} {
		if code, body := quotaCall(t, h, http.MethodGet, target); code != http.StatusOK || body["kinds"] == nil {
			t.Fatalf("GET %s = %d %v", target, code, body)
		}
	}
	if got := rec.seen(&rec.refresh); !slices.Equal(got, []string{"gpu", "gpu"}) {
		t.Fatalf("refreshed hosts = %q, want the last host of each query", got)
	}
	code, body := quotaCall(t, h, http.MethodGet, "/api/quota?refresh=1&refresh=0&x=%zz&%FF=1")
	if code != http.StatusOK || body["kinds"] == nil {
		t.Fatalf("plain read = %d %v", code, body)
	}
	if got := rec.seen(&rec.refresh); len(got) != 2 {
		t.Fatalf("a trailing refresh=0 still refreshed: %q", got)
	}
	if code, body := quotaCall(t, h, http.MethodGet, "/api/quota?refresh=1&host=gpu&host=nowhere"); code != http.StatusNotFound || body["host"] != "nowhere" {
		t.Fatalf("last unknown host = %d %v", code, body)
	}
}

func TestQuotaProbeAndSnoozeClearTakeTheLastOfARepeatedQueryKey(t *testing.T) {
	h, rec := quotaQueryFixture(t)
	if code, body := quotaCall(t, h, http.MethodPost, "/api/quota/probe?kind=codex&kind=claude&host=nowhere&host=gpu&account=cc1&account=cc2"); code != http.StatusOK || body["key"] != "claude" {
		t.Fatalf("probe = %d %v", code, body)
	}
	if got := rec.seen(&rec.probes); !slices.Equal(got, []string{"gpu"}) {
		t.Fatalf("probed hosts = %q", got)
	}
	if got := rec.seen(&rec.accounts); !slices.Equal(got, []string{"cc2"}) {
		t.Fatalf("probed accounts = %q", got)
	}
	if code, body := quotaCall(t, h, http.MethodPost, "/api/quota/probe?kind=claude&kind=codex"); code != http.StatusBadRequest || body["error"] != "bad_request" {
		t.Fatalf("probe with a last non-claude kind = %d %v", code, body)
	}
	if code, body := quotaCall(t, h, http.MethodDelete, "/api/quota/reset-credit/snooze?key=gpu%2Fcodex&key=%E9%A1%8D%FF"); code != http.StatusOK || body["key"] != "額�" || body["cleared"] != true {
		t.Fatalf("snooze clear = %d %v", code, body)
	}
	if got := rec.seen(&rec.cleared); !slices.Equal(got, []string{"額�"}) {
		t.Fatalf("cleared keys = %q", got)
	}
}
