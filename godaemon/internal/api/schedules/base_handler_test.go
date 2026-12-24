package schedules

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agycopy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules/schedulestest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	mgrToken  = "tok-m-0123456789abcdef0123456789"
	peerToken = "tok-p-0123456789abcdef0123456789"
	cxToken   = "tok-x-0123456789abcdef0123456789"
)

const baseHandlerSeed = `
INSERT INTO projects (id, path, label, created_at, mode) VALUES ('pe', '/tmp/pe', 'E', '2026-01-01T00:00:00Z', 'expert');
INSERT INTO projects (id, path, label, created_at) VALUES ('pa', '/tmp/pa', 'A', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES
  ('bot-m', 'pe', 'm', 'claude', '` + mgrToken + `', '2026-01-01T00:00:00Z', 'manager'),
  ('bot-x', 'pe', 'x', 'codex', '` + cxToken + `', '2026-01-01T00:00:00Z', 'executor'),
  ('bot-c', 'pe', 'c', 'claude', 'tok-c-0123456789abcdef0123456789', '2026-01-01T00:00:00Z', 'executor'),
  ('bot-p', 'pa', 'p', 'claude', '` + peerToken + `', '2026-01-01T00:00:00Z', 'manager');
INSERT INTO runs (id, bot_id, state, native_session_id, started_at, ended_at) VALUES ('r-x', 'bot-x', 'stopped', 'sid-1', '2026-01-01T00:00:00Z', '2026-01-01T00:01:00Z');
`

type noLife struct{}

func (noLife) StartBotWith(context.Context, ports.BotID, ports.StartOpts) (ports.RunID, error) {
	return "", ports.NewLcConflict("unused", nil)
}

func (noLife) RestartBotWith(context.Context, ports.BotID, ports.StartOpts) (ports.RunID, error) {
	return "", ports.NewLcConflict("unused", nil)
}

type noAgy struct{}

func (noAgy) CloneRegistered(context.Context, agycopy.Owner, string, *string) (string, func(), error) {
	return "", func() {}, ports.NewLcConflict("unused", nil)
}

func (noAgy) SweepCopies(context.Context, *string) (int, error) { return 0, nil }

func (noAgy) PromptRelayedQueueable(context.Context, ports.BotID, string, string, *string, ports.QueueClass) (ports.PromptOut, error) {
	return ports.PromptOut{}, ports.NewLcConflict("unused", nil)
}

func (noAgy) BindAgySession(context.Context, db.Run, string) error { return nil }

func configureBase(t *testing.T, withBase bool) *depstest.Unhandled {
	t.Helper()
	store, _ := testdb.ShadowStore(t, baseHandlerSeed)
	d, _ := schedulestest.Deps(context.Background())
	host, err := schedules.NewLiveHost(d)
	if err != nil {
		t.Fatal(err)
	}
	var base *schedules.BaseService
	if withBase {
		base = schedules.NewBaseService(store, noLife{}, schedules.AgyBase{Copies: noAgy{}, Prompts: noAgy{}, Sessions: noAgy{}})
	}
	ConfigureWithBase(store, schedules.NewRunner(store, host), host, base)
	t.Cleanup(Reset)
	dir, ro := testdb.Fresh(t, baseHandlerSeed)
	return depstest.Live(t, deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(handlerToken)})
}

func body(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return v
}

func TestBaseSnapshotRoundTripForTheUser(t *testing.T) {
	configureBase(t, true)
	user := []string{"X-AM-Token", handlerToken}
	if w := send(http.MethodGet, "/api/bots/bot-x/base-snapshot", "", user...); w.Code != http.StatusOK || body(t, w.Body.Bytes())["locked"] != false {
		t.Fatalf("get = %d %s", w.Code, w.Body)
	}
	w := send(http.MethodPut, "/api/bots/bot-x/base-snapshot", "", user...)
	if v := body(t, w.Body.Bytes()); w.Code != http.StatusOK || v["session_id"] != "sid-1" || v["locked_by"] != "user" {
		t.Fatalf("lock = %d %s", w.Code, w.Body)
	}
	if w := send(http.MethodPut, "/api/bots/bot-c/base-snapshot", "", user...); w.Code != http.StatusBadRequest || body(t, w.Body.Bytes())["reason"] != "base_snapshot_unsupported_kind" {
		t.Fatalf("claude lock = %d %s", w.Code, w.Body)
	}
	if w := send(http.MethodPost, "/api/bots/bot-c/base-snapshot/build", "", user...); w.Code != http.StatusBadRequest || body(t, w.Body.Bytes())["reason"] != "base_snapshot_unsupported_kind" {
		t.Fatalf("claude build = %d %s", w.Code, w.Body)
	}
	if w := send(http.MethodPost, "/api/bots/bot-x/base-snapshot/build", "", user...); w.Code != http.StatusAccepted || body(t, w.Body.Bytes())["locked"] != true {
		t.Fatalf("build = %d %s", w.Code, w.Body)
	}
	if w := send(http.MethodDelete, "/api/bots/bot-x/base-snapshot", "", user...); w.Code != http.StatusOK || body(t, w.Body.Bytes())["locked"] != false {
		t.Fatalf("clear = %d %s", w.Code, w.Body)
	}
	if w := send(http.MethodGet, "/api/bots/nope/base-snapshot", "", user...); w.Code != http.StatusNotFound {
		t.Fatalf("missing bot = %d %s", w.Code, w.Body)
	}
}

func TestOnlyTheUserAndTheExpertManagerMayUseTheBaseSnapshot(t *testing.T) {
	up := configureBase(t, true)
	for _, who := range [][]string{{"bot-p", peerToken}, {"bot-x", cxToken}} {
		for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			w := send(m, "/api/bots/bot-x/base-snapshot", "", "X-AM-Bot-Id", who[0], "X-AM-Bot-Token", who[1])
			if w.Code != http.StatusForbidden {
				t.Fatalf("%s by %s = %d %s, want 403", m, who[0], w.Code, w.Body)
			}
		}
	}
	mgr := []string{"X-AM-Bot-Id", "bot-m", "X-AM-Bot-Token", mgrToken}
	w := send(http.MethodPut, "/api/bots/bot-x/base-snapshot", "", mgr...)
	if v := body(t, w.Body.Bytes()); w.Code != http.StatusOK || v["locked_by"] != "bot-m" {
		t.Fatalf("manager lock = %d %s", w.Code, w.Body)
	}
	if w := send(http.MethodDelete, "/api/bots/bot-x/base-snapshot", "", mgr...); w.Code != http.StatusOK {
		t.Fatalf("manager clear = %d %s", w.Code, w.Body)
	}
	if seen := up.Seen(); len(seen) != 0 {
		t.Fatalf("requests that reached no Go handler: %v", seen)
	}
}

func TestBaseSnapshotAnswersNotWiredUntilABaseServiceIsConfigured(t *testing.T) {
	up := configureBase(t, false)
	w := send(http.MethodGet, "/api/bots/bot-x/base-snapshot", "", "X-AM-Token", handlerToken)
	if w.Code != http.StatusServiceUnavailable || w.Body.String() != `{"error":"unavailable","reason":"live_not_wired"}` || len(up.Seen()) != 0 {
		t.Fatalf("without a base service the route must answer 503 live_not_wired, got %d %s unhandled=%v", w.Code, w.Body, up.Seen())
	}
}
