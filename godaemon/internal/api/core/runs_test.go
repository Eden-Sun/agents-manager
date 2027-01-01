package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expectreq"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relaypolicy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	testUIToken = "ui-token-for-core-tests-0123456789abcdef"
	plainToken  = "bot-token-plain-0123456789abcdef0123"
	agmToken    = "bot-token-agm-0123456789abcdef012345"
)

const authSeed = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p', '/tmp/p', 'p', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES
  ('b', 'p', 'target', 'claude', 'bot-token-target-0123456789abcdef01', '2026-01-01T00:00:00Z', 'user'),
  ('plain', 'p', 'plain', 'claude', '%s', '2026-01-01T00:00:00Z', 'user'),
  ('agm', 'p', 'agm', 'claude', '%s', '2026-01-01T00:00:00Z', 'user');
INSERT INTO supervisor_roles (role, bot_id, created_at, updated_at) VALUES ('responder', 'agm', 't', 't');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c', 'b', 't');
INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, created_at)
  VALUES ('tq', 'c', 'web', 'queued', 'pending', 'crid-q', 't');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at, relay_from, relay_unverified)
  VALUES ('mq', 'c', 'tq', 'user', 'queued text', 'web', 't', 'plain', 0);
`

const shadowSeed = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p', '/tmp/p', 'p', 't');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, role) VALUES
  ('b', 'p', 'target', 'claude', 'tok', 't', 'user', NULL),
  ('cx', 'p', 'cx', 'codex', 'tok-cx', 't', 'user', NULL),
  ('api', 'p', 'api', 'claude-api', 'h2', 't', 'user', NULL),
  ('adv', 'p', 'adv', 'claude-api', 'h3', 't', 'user', 'advisor'),
  ('oa', 'p', 'oa', 'openai-api', 'h4', 't', 'user', NULL),
  ('share', 'p', 'share', 'claude', 'h5', 't', 'user', NULL);
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, deleted_at) VALUES ('gone', 'p', 'gone', 'claude', 'tok', 't', 'user', 't');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('share', 'trusted', '/tmp/w', 't');
`

type fakes struct {
	agyFallback map[string]*expertcluster.ClaudeFallback
	calls       []string
	err         error
	stopped     bool
	withdrawn   start.WithdrawnPrompt
	abort       stop.AbortResult
	out         ports.PromptOut
	relays      []prompt.RelaySrc
	tz          string
	agentsErr   error
	recheck     RecheckResult
	clusters    []expertcluster.Cluster
	scope       *expertcluster.Scope
	reconcile   func()
	followups   map[string]map[string]any
	followed    []string
	start       func(bot string) error
	intercept   map[string]any
	idle        bool
	claim       *string
	capHit      bool
	apiStart    *string
	apiOut      ports.PromptOut
	apiErr      error
}

func (f *fakes) Intercept(_ context.Context, in responder.Incoming) (map[string]any, error) {
	f.calls = append(f.calls, "intercept:"+in.TargetBotID+":"+in.FromBotID)
	return f.intercept, nil
}
func (f *fakes) MemberIdle(context.Context, string) bool { return f.idle }
func (f *fakes) ClaimTarget(_ context.Context, _, bot, _ string) (*string, error) {
	f.calls = append(f.calls, "claim:"+bot)
	if f.claim == nil {
		return &bot, nil
	}
	return f.claim, nil
}
func (f *fakes) SkipRefused(_, bot string) { f.calls = append(f.calls, "skip:"+bot) }
func (f *fakes) TotalCapReached(context.Context, string) (bool, string, string, error) {
	return f.capHit, "1", "1.5", nil
}
func (f *fakes) NativeStart(_ context.Context, bot string) (*string, error) {
	f.calls = append(f.calls, "api-start:"+bot)
	return f.apiStart, nil
}
func (f *fakes) APINativePromptTTL(_ context.Context, bot ports.BotID, text, crid string, ttl int64, attachments []string, _ *string) (ports.PromptOut, error) {
	f.calls = append(f.calls, fmt.Sprintf("api-prompt:%s:%s:%s:%d:%v", bot, text, crid, ttl, attachments))
	return f.apiOut, f.apiErr
}

func (f *fakes) StartBot(_ context.Context, bot ports.BotID) (ports.RunID, error) {
	f.calls = append(f.calls, "start:"+bot)
	if f.start == nil {
		return "", nil
	}
	return "", f.start(bot)
}

func (f *fakes) RedirectedOpen(context.Context, string, string) (bool, error) { return false, nil }
func (f *fakes) Acting(context.Context, string) bool                          { return false }
func (f *fakes) FollowupView(_ context.Context, id, _, _ string, turn, notified *string, _ relay.FollowCfg) map[string]any {
	f.followed = append(f.followed, id)
	if turn == nil || notified == nil {
		return nil
	}
	return f.followups[id]
}
func (f *fakes) SessionForHost(context.Context, string) (string, bool) { return "test", true }
func (f *fakes) ReconcileHostThrottled(_ context.Context, host string) (bool, error) {
	f.calls = append(f.calls, "reconcile:"+host)
	if f.reconcile != nil {
		f.reconcile()
	}
	return true, nil
}
func (f *fakes) SenderScope(context.Context, db.Bot) (*expertcluster.Scope, error) {
	return f.scope, nil
}
func (f *fakes) ProjectClusters(context.Context, string) ([]expertcluster.Cluster, error) {
	return f.clusters, nil
}
func (f *fakes) AgyClaudeFallback(_ context.Context, id string) (*expertcluster.ClaudeFallback, error) {
	return f.agyFallback[id], nil
}

func (f *fakes) ProjectExecutors(context.Context, string) ([]expertcluster.Member, error) {
	var out []expertcluster.Member
	for _, c := range f.clusters {
		out = append(out, c.Members...)
	}
	return out, nil
}

func (f *fakes) Recheck(ctx context.Context, bot string) (RecheckResult, error) {
	f.calls = append(f.calls, fmt.Sprintf("recheck:%s:%v", bot, ctx.Done() == nil))
	return f.recheck, f.err
}

func (f *fakes) AgentsFresh(context.Context) (ports.AgentsConfig, error) {
	return ports.AgentsConfig{UserTimeZone: f.tz}, f.agentsErr
}

func (f *fakes) StopBot(_ context.Context, bot ports.BotID) (bool, error) {
	f.calls = append(f.calls, "stop:"+bot)
	return f.stopped, f.err
}
func (f *fakes) InterruptTurn(_ context.Context, bot ports.BotID, expect *ports.TurnID) error {
	turn := "-"
	if expect != nil {
		turn = *expect
	}
	f.calls = append(f.calls, "interrupt:"+bot+":"+turn)
	return f.err
}
func (f *fakes) AbortTurns(_ context.Context, bot ports.BotID, target *stop.AbortTarget) (stop.AbortResult, error) {
	t := "-"
	if target != nil {
		t = target.RunID + "/" + target.TurnID
	}
	f.calls = append(f.calls, "abort:"+bot+":"+t)
	return f.abort, f.err
}
func (f *fakes) SendQueuedNow(_ context.Context, bot ports.BotID, expect *ports.RunID) error {
	run := "-"
	if expect != nil {
		run = *expect
	}
	f.calls = append(f.calls, "queued-now:"+bot+":"+run)
	return f.err
}
func (f *fakes) WithdrawTurn(_ context.Context, turn ports.TurnID) (start.WithdrawnPrompt, error) {
	f.calls = append(f.calls, "withdraw:"+turn)
	return f.withdrawn, f.err
}
func (f *fakes) WithdrawTurnBySender(_ context.Context, turn ports.TurnID, sender string) error {
	f.calls = append(f.calls, "withdraw-by:"+turn+":"+sender)
	return f.err
}
func (f *fakes) SendQueuedTurnNow(_ context.Context, turn ports.TurnID, expectRun string) (ports.PromptOut, error) {
	f.calls = append(f.calls, "turn-now:"+turn+":"+expectRun)
	return ports.PromptOut{TurnID: "tn", MessageID: "mn", Delivery: "ok"}, f.err
}
func (f *fakes) AbandonTurn(_ context.Context, turn ports.TurnID) error {
	f.calls = append(f.calls, "abandon:"+turn)
	return f.err
}

func (f *fakes) prompted(call, bot, text, crid string, attachments []string, relay prompt.RelaySrc, flag bool, draft *string) (ports.PromptOut, error) {
	d := "-"
	if draft != nil {
		d = *draft
	}
	f.calls = append(f.calls, fmt.Sprintf("%s:%s:%s:%s:%v:%v:%s", call, bot, text, crid, attachments, flag, d))
	f.relays = append(f.relays, relay)
	return f.out, f.err
}
func (f *fakes) PromptFromAPI(_ context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, draft *string) (ports.PromptOut, error) {
	return f.prompted("prompt", bot, text, crid, attachments, relay, sendNow, draft)
}
func (f *fakes) PromptFromAPIQueueIfBusy(_ context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, draft *string) (ports.PromptOut, error) {
	return f.prompted("queue-if-busy", bot, text, crid, attachments, relay, sendNow, draft)
}
func (f *fakes) PromptStartingOrQueue(_ context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, queueIfBusy bool) (ports.PromptOut, error) {
	return f.prompted("starting", bot, text, crid, attachments, relay, queueIfBusy, nil)
}
func (f *fakes) SubmitComposerDraft(_ context.Context, bot, expect, crid string) (ports.PromptOut, error) {
	return f.prompted("submit-draft", bot, "", crid, nil, prompt.RelaySrc{}, false, &expect)
}

type env struct {
	h     http.Handler
	up    *depstest.Unhandled
	f     *fakes
	store *db.CoreStore
}

var (
	templateOnce sync.Once
	template     []byte
	templateErr  error
)

func schemaFile(t *testing.T, dir, seed string) string {
	t.Helper()
	templateOnce.Do(func() {
		live, _ := testdb.Fresh(t, "")
		path := filepath.Join(t.TempDir(), db.FileName)
		src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
		if err != nil {
			templateErr = err
			return
		}
		defer src.Close()
		if _, templateErr = src.Exec("VACUUM INTO '" + path + "'"); templateErr == nil {
			template, templateErr = os.ReadFile(path)
		}
	})
	if templateErr != nil {
		t.Fatal(templateErr)
	}
	path := db.Path(dir)
	if err := os.WriteFile(path, template, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	_, err = raw.Exec(seed)
	if err = errors.Join(err, raw.Close()); err != nil {
		t.Fatal(err)
	}
	return path
}

func openAuthDB(t *testing.T, extra string) *sql.DB {
	t.Helper()
	dir := t.TempDir()
	schemaFile(t, dir, fmt.Sprintf(authSeed, plainToken, agmToken)+extra)
	ro, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	return ro
}

func openShadow(t *testing.T) *db.CoreStore {
	t.Helper()
	live := t.TempDir()
	schemaFile(t, live, "")
	path := schemaFile(t, t.TempDir(), shadowSeed)
	shadow, err := db.OpenShadowRW(path, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shadow.Close() })
	store, err := db.NewCoreStore(shadow)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvWith(t, "")
}

func newEnvWith(t *testing.T, liveSeed string) *env {
	t.Helper()
	up := depstest.Live(t, deps.Deps{DB: openAuthDB(t, liveSeed), UIToken: auth.Fixed(testUIToken)})
	store := openShadow(t)
	f := &fakes{stopped: true}
	if err := Configure(Runtime{Store: store, Tasks: &portstest.FakeBgTasks{}, Stop: f, Queued: f, Withdraw: f, Abandon: f, TurnNow: f, Prompt: f, Starting: f, Drafts: f, Typist: f, Draft: f, Relay: &relay.Deps{Store: store, Locks: relay.NewLocks()}, Inbox: hookinbox.Inbox{DB: store, Clock: portstest.NewFakeClock(1_700_000_000_000)}, Hooks: f, Agents: f, Recheck: f,
		Policy: relaypolicy.Policy{Store: store, Deputy: f}, Cluster: f, Sessions: f, Reconcile: f, Followups: f,
		BotPromptPorts: BotPromptPorts{Starter: f, Claims: f, Intercept: f, Requests: &expectreq.Store{DB: store, Locks: relay.NewLocks()}, APICap: f, APIStart: f, APIPrompt: f}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Reset)
	return &env{h: routes.Handler(http.NotFoundHandler()), up: up, f: f, store: store}
}

var (
	asUser  = []string{"X-AM-Token", testUIToken}
	asPlain = []string{"X-AM-Bot-Id", "plain", "X-AM-Bot-Token", plainToken}
	asAGM   = []string{"X-AM-Bot-Id", "agm", "X-AM-Bot-Token", agmToken}
)

func (e *env) do(method, path, body string, headers []string) *httptest.ResponseRecorder {
	return e.serve(e.req(method, path, body, headers))
}

func (e *env) serve(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func (e *env) req(method, path, body string, headers []string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "127.0.0.1"
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	return r
}

func want(t *testing.T, w *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if w.Code != status || strings.TrimSpace(w.Body.String()) != body {
		t.Fatalf("got %d %s, want %d %s", w.Code, w.Body, status, body)
	}
}

func (e *env) calls(t *testing.T, want string) {
	t.Helper()
	if got := strings.Join(e.f.calls, ","); got != want {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

func TestStopAnswers200WhenARunWasStoppedAnd204OtherwiseLikeRust(t *testing.T) {
	e := newEnv(t)
	want(t, e.do(http.MethodPost, "/api/bots/b/stop", "", asUser), http.StatusOK, `{}`)
	e.f.stopped = false
	w := e.do(http.MethodPost, "/api/bots/b/stop", "", asUser)
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
	e.calls(t, "stop:b,stop:b")
}

func TestInterruptTakesAnOptionalTurnID(t *testing.T) {
	e := newEnv(t)
	want(t, e.do(http.MethodPost, "/api/bots/b/interrupt", "", asUser), http.StatusOK, `{}`)
	want(t, e.do(http.MethodPost, "/api/bots/b/interrupt", `{"turn_id":"t1"}`, asUser), http.StatusOK, `{}`)
	want(t, e.do(http.MethodPost, "/api/bots/b/interrupt", `{}`, asUser), http.StatusOK, `{}`)
	e.calls(t, "interrupt:b:-,interrupt:b:t1,interrupt:b:-")
}

func TestAnExpertManagerInterruptsAnExecutorLikeTheUser(t *testing.T) {
	e := newEnvWith(t, promptBots+`
UPDATE projects SET mode='expert' WHERE id='p';
UPDATE bots SET role='executor' WHERE id='alfa';
UPDATE bots SET role='advisor' WHERE id='bravo';`)
	want(t, e.do(http.MethodPost, "/api/bots/alfa/interrupt", `{"turn_id":"t1"}`, asMgr), http.StatusOK, `{}`)
	want(t, e.do(http.MethodPost, "/api/bots/alfa/interrupt", "", asMgr), http.StatusOK, `{}`)
	for target, who := range map[string][]string{"bravo": asMgr, "mgr": asAlfa, "alfa": asAlfa} {
		if w := e.do(http.MethodPost, "/api/bots/"+target+"/interrupt", "", who); w.Code != http.StatusForbidden {
			t.Errorf("%s by %s = %d %s", target, who[1], w.Code, w.Body)
		}
	}
	e.calls(t, "interrupt:alfa:t1,interrupt:alfa:-")
}

func TestInterruptRejectsANonStringTurnIDWithoutForwarding(t *testing.T) {
	e := newEnv(t)
	w := e.do(http.MethodPost, "/api/bots/b/interrupt", `{"turn_id":1}`, asUser)
	wantBody := `{"error":"bad_request","message":"Failed to deserialize the JSON body into the target type: turn_id: invalid type: integer ` + "`1`" + `, expected a string at line 1 column 12"}`
	if w.Code != http.StatusUnprocessableEntity || w.Body.String() != wantBody || len(e.up.Seen()) != 0 {
		t.Fatalf("got %d %s hits %v, want 422 %s", w.Code, w.Body, e.up.Seen(), wantBody)
	}
	e.calls(t, "")
}

func TestAbortNeedsBothExpectedIDsOrNeither(t *testing.T) {
	e := newEnv(t)
	e.f.abort = stop.AbortResult{Aborted: []ports.TurnID{"t1"}}
	w := e.do(http.MethodPost, "/api/bots/b/abort", "", asUser)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"aborted":["t1"]`) {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	want(t, e.do(http.MethodPost, "/api/bots/b/abort?expected_run_id=r", "", asUser), http.StatusBadRequest,
		`{"error":"bad_request","message":"expected_run_id and expected_turn_id must be given together"}`)
	want(t, e.do(http.MethodPost, "/api/bots/b/abort?expected_run_id=r&expected_turn_id=", "", asUser), http.StatusBadRequest,
		`{"error":"bad_request","message":"expected_run_id and expected_turn_id must be given together"}`)
	e.do(http.MethodPost, "/api/bots/b/abort?expected_run_id=r&expected_turn_id=t", "", asUser)
	e.calls(t, "abort:b:-,abort:b:r/t")
}

func TestSendQueuedNowIsUserOnlyAndAnswersSent(t *testing.T) {
	e := newEnv(t)
	want(t, e.do(http.MethodPost, "/api/bots/b/send-queued-now", `{"expect_run_id":"r1"}`, asUser), http.StatusOK, `{"sent":true}`)
	w := e.do(http.MethodPost, "/api/bots/b/send-queued-now", "", asAGM)
	if w.Code != http.StatusForbidden {
		t.Fatalf("agm got %d %s", w.Code, w.Body)
	}
	e.calls(t, "queued-now:b:r1")
}

func TestUserOrAgmRoutesRefuseAPlainBotAndAdmitTheAGM(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct{ plain, agm string }{
		{"/api/bots/plain/stop", "/api/bots/agm/stop"},
		{"/api/bots/plain/interrupt", "/api/bots/agm/interrupt"},
		{"/api/bots/plain/abort", "/api/bots/agm/abort"},
	} {
		if w := e.do(http.MethodPost, c.plain, "", asPlain); w.Code != http.StatusForbidden {
			t.Fatalf("plain bot %s = %d %s", c.plain, w.Code, w.Body)
		}
		if w := e.do(http.MethodPost, c.agm, "", asAGM); w.Code != http.StatusOK {
			t.Fatalf("agm %s = %d %s", c.agm, w.Code, w.Body)
		}
	}
	if w := e.do(http.MethodPost, "/api/turns/tq/abandon", "", asPlain); w.Code != http.StatusForbidden {
		t.Fatalf("plain abandon = %d %s", w.Code, w.Body)
	}
	e.calls(t, "stop:agm,interrupt:agm:-,abort:agm:-")
	if len(e.up.Seen()) != 0 {
		t.Fatalf("reached Rust: %v", e.up.Seen())
	}
}

func TestWithdrawByTheUserRestoresTheTextAndBySenderOnlyMarksIt(t *testing.T) {
	e := newEnv(t)
	e.f.withdrawn = start.WithdrawnPrompt{Text: "hello"}
	want(t, e.do(http.MethodPost, "/api/turns/tq/withdraw", "", asUser), http.StatusOK, `{"attachments":[],"text":"hello"}`)
	want(t, e.do(http.MethodPost, "/api/turns/tq/withdraw", "", asPlain), http.StatusOK, `{"withdrawn":true}`)
	if w := e.do(http.MethodPost, "/api/turns/tq/withdraw", "", asAGM); w.Code != http.StatusForbidden {
		t.Fatalf("a bot that did not send it = %d %s", w.Code, w.Body)
	}
	e.calls(t, "withdraw:tq,withdraw-by:tq:plain")
}

func TestSendTurnNowIsUserOnlyAndNeedsTheExpectedRun(t *testing.T) {
	e := newEnv(t)
	w := e.do(http.MethodPost, "/api/turns/tq/send-now", `{"expect_run_id":"r1"}`, asUser)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"turn_id":"tn"`) {
		t.Fatalf("user got %d %s", w.Code, w.Body)
	}
	want(t, e.do(http.MethodPost, "/api/turns/tq/send-now", `{"expect_run_id":""}`, asUser), http.StatusBadRequest,
		`{"error":"bad_request","message":"expect_run_id must not be empty"}`)
	for _, who := range [][]string{asPlain, asAGM} {
		if w := e.do(http.MethodPost, "/api/turns/tq/send-now", `{"expect_run_id":"r1"}`, who); w.Code != http.StatusForbidden {
			t.Fatalf("bot got %d %s", w.Code, w.Body)
		}
	}
	e.f.err = ports.NewLcConflict("turn_not_queued", map[string]any{"turn_id": "tq"})
	want(t, e.do(http.MethodPost, "/api/turns/tq/send-now", `{"expect_run_id":"r1"}`, asUser), http.StatusConflict,
		`{"error":"conflict","reason":"turn_not_queued","turn_id":"tq"}`)
	e.calls(t, "turn-now:tq:r1,turn-now:tq:r1")
}

func TestLifecycleErrorsKeepTheRustResponseShape(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		err    error
		status int
		body   string
	}{
		{&ports.LcError{Kind: ports.LcNotFound, Message: "turn"}, http.StatusNotFound, `{"error":"not_found","what":"turn"}`},
		{ports.NewLcConflict("turn is not waiting in the queue", map[string]any{"turn_id": "tq"}), http.StatusConflict, `{"error":"conflict","reason":"turn is not waiting in the queue","turn_id":"tq"}`},
		{&ports.LcError{Kind: ports.LcUpstream, Message: "db down"}, http.StatusBadGateway, `{"error":"upstream","message":"db down"}`},
		{errors.New("plain"), http.StatusBadGateway, `{"error":"upstream","message":"plain"}`},
	}
	for _, c := range cases {
		e.f.err = c.err
		want(t, e.do(http.MethodPost, "/api/turns/tq/abandon", "", asUser), c.status, c.body)
	}
	e.f.err = &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "busy"}}
	w := e.do(http.MethodPost, "/api/bots/b/stop", "", asUser)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "10" {
		t.Fatalf("got %d retry=%q", w.Code, w.Header().Get("Retry-After"))
	}
	e.f.err = &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"retry_after_secs": float64(0)}}
	if w := e.do(http.MethodPost, "/api/bots/b/stop", "", asUser); w.Header().Get("Retry-After") != "1" {
		t.Fatalf("retry floor = %q", w.Header().Get("Retry-After"))
	}
}

func TestAnUnconfiguredRuntimeAnswersNotWired(t *testing.T) {
	e := newEnv(t)
	Reset()
	w := e.do(http.MethodPost, "/api/bots/b/stop", "", asUser)
	if w.Code != http.StatusServiceUnavailable || w.Body.String() != `{"error":"unavailable","reason":"live_not_wired"}` || len(e.up.Seen()) != 0 || len(e.f.calls) != 0 {
		t.Fatalf("got %d %s unhandled %v calls %v", w.Code, w.Body, e.up.Seen(), e.f.calls)
	}
}

func TestConfigureRefusesNilDeps(t *testing.T) {
	if !errors.Is(Configure(Runtime{}), ErrMissingDeps) {
		t.Fatal("nil deps must be refused")
	}
}

func (f *fakes) SendKeys(_ context.Context, bot string, keys []string, expect *string) error {
	run := "-"
	if expect != nil {
		run = *expect
	}
	f.calls = append(f.calls, fmt.Sprintf("keys:%s:%v:%s", bot, keys, run))
	return f.err
}

func (f *fakes) SendTextRecorded(_ context.Context, bot, text string, enter bool, expect *string, record bool) (*db.Message, error) {
	run := "-"
	if expect != nil {
		run = *expect
	}
	f.calls = append(f.calls, fmt.Sprintf("text:%s:%d:%v:%s:%v", bot, len(text), enter, run, record))
	if f.err != nil || !record {
		return nil, f.err
	}
	return &db.Message{ID: "m-rec"}, nil
}

func (f *fakes) ComposerDraft(_ context.Context, bot string) (map[string]any, error) {
	f.calls = append(f.calls, "draft:"+bot)
	return map[string]any{"draft": "hi", "token": "tok"}, f.err
}

func (f *fakes) WakeInbox() { f.calls = append(f.calls, "wake") }

func (f *fakes) OfferStatusline(b hookrecv.HookBody) {
	f.calls = append(f.calls, "statusline:"+b.BotID+":"+b.Provider)
}
