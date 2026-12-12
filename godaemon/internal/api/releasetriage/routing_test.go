package releasetriage

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/changelog"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const s9Fixture = "../../../../crates/am-base/src/release_triage/fixtures/claude_2.1.276-278.md"

const s9UI = "s9-ui-token"

const s9Seed = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1', '/srv/p1', 'p1', 'local', '2026-12-12T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, inject_hooks, hook_token, created_at) VALUES
 ('worker', 'p1', 'worker', 'claude', 1, 'tok-worker', '2026-12-12T00:00:00.000Z'),
 ('child', 'p1', 'child', 'claude', 1, 'tok-child', '2026-12-12T00:00:00.000Z'),
 ('stranger', 'p1', 'stranger', 'claude', 1, 'tok-stranger', '2026-12-12T00:00:00.000Z'),
 ('next', 'p1', 'next', 'claude', 1, 'tok-next', '2026-12-12T00:00:00.000Z'),
 ('held', 'p1', 'held', 'claude', 1, 'tok-held', '2026-12-12T00:00:00.000Z'),
 ('responder', 'p1', 'responder', 'claude', 1, 'tok-responder', '2026-12-12T00:00:00.000Z');
UPDATE bots SET parent_bot_id = 'worker' WHERE id = 'child';`

type s9Model struct{}

func (s9Model) Enabled(context.Context) bool { return true }

func (s9Model) Call(context.Context, string, string, map[string]any, int) (releasetriage.ModelReply, *releasetriage.ModelFail) {
	return releasetriage.ModelReply{}, &releasetriage.ModelFail{Kind: "unscripted", Detail: "S-9 routes never ask the model"}
}

type s9Gh struct{}

func (s9Gh) PortMode() ports.Mode { return ports.ModeLive }

func (s9Gh) Run(context.Context, string, []string) (string, error) {
	return "", errors.New("S-9 routes never run gh with publish off")
}

type s9Rig struct {
	store *db.CoreStore
	raw   *sql.DB
}

func s9New(t *testing.T) *s9Rig {
	t.Helper()
	store, path := testdb.ShadowStore(t, s9Seed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	cfg := config.DefaultConfig()
	Configure(releasetriage.New(releasetriage.Options{
		Store:  store,
		Config: func() (config.Config, error) { return cfg, nil },
		Gh:     s9Gh{},
		Emit:   func(string, map[string]any) {},
		Model:  s9Model{},
		Gap:    func() string { return "" },
	}))
	t.Cleanup(Reset)
	deps.Configure(deps.Deps{Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	return &s9Rig{store: store, raw: raw}
}

func s9User() http.Header { return http.Header{"X-Am-Token": {s9UI}} }

func s9Bot(id string) http.Header {
	return http.Header{"X-Am-Bot-Id": {id}, "X-Am-Bot-Token": {"tok-" + id}}
}

func (r *s9Rig) do(t *testing.T, principal http.Header, handler http.HandlerFunc, path string, body any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range principal {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	auth.Middleware(auth.Resolver{DB: r.raw, UIToken: auth.Fixed(s9UI)})(handler).ServeHTTP(rec, req)
	if rec.Code == http.StatusTeapot {
		t.Fatalf("the request was forwarded to Rust: %s %s", path, rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (r *s9Rig) exec(t *testing.T, stmt string, args ...any) {
	t.Helper()
	if _, err := r.raw.Exec(stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func (r *s9Rig) seed(t *testing.T, version string) []triageledger.Entry {
	t.Helper()
	raw, err := os.ReadFile(s9Fixture)
	if err != nil {
		t.Fatal(err)
	}
	var sec *changelog.Section
	for _, s := range changelog.SourceSections("claude", string(raw)) {
		if s.Version == version {
			s := s
			sec = &s
		}
	}
	if sec == nil {
		t.Fatalf("fixture has no section for %s", version)
	}
	entries, err := releasetriage.BuildEntries("claude", *sec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := triageledger.InsertVersion(context.Background(), r.store, "claude", version, entries); err != nil {
		t.Fatal(err)
	}
	return entries
}

func s9Row(t *testing.T, r *s9Rig, version string) triageledger.Row {
	t.Helper()
	row, err := triageledger.Get(context.Background(), r.store, "claude", version)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil {
		t.Fatalf("no ledger row for %s", version)
	}
	return *row
}

func s9Judged(entries []triageledger.Entry) []triageledger.Entry {
	var out []triageledger.Entry
	for _, e := range entries {
		if e.Bucket != triageledger.BucketDropped {
			out = append(out, e)
		}
	}
	return out
}

func s9Body(version string, entries []triageledger.Entry, verdict string, gen *int64, issues []map[string]any) map[string]any {
	verdicts := []map[string]any{}
	for _, e := range s9Judged(entries) {
		verdicts = append(verdicts, map[string]any{"entry_id": e.ID, "verdict": verdict, "reason": "r", "module": "m"})
	}
	if issues == nil {
		issues = []map[string]any{}
	}
	body := map[string]any{"kind": "claude", "version": version, "verdicts": verdicts, "issues": issues}
	if gen != nil {
		body["dispatch_gen"] = *gen
	}
	return body
}

func s9Issue(entries []triageledger.Entry, dup any) []map[string]any {
	return []map[string]any{{
		"entry_ids": []string{s9Judged(entries)[0].ID}, "title": "t", "goal": "g", "suggestion": "s", "acceptance": "a", "duplicate_of": dup,
	}}
}

func s9Gen(n int64) *int64 { return &n }

func s9Dispatch(t *testing.T, r *s9Rig, bot string, versions ...string) {
	t.Helper()
	code, out := r.do(t, s9User(), postDispatched, "/api/release-triage/dispatched", map[string]any{"kind": "claude", "versions": versions, "bot_id": bot})
	if code != http.StatusOK {
		t.Fatalf("dispatch to %s: %d %v", bot, code, out)
	}
}

func s9Verdict(t *testing.T, r *s9Rig, principal http.Header, body map[string]any) (int, map[string]any) {
	t.Helper()
	return r.do(t, principal, postVerdicts, "/api/release-triage/verdicts", body)
}

func TestS9DispatchingANonPendingVersionIsA409AndMovesNothing(t *testing.T) {
	r := s9New(t)
	r.seed(t, "2.1.277")
	r.seed(t, "2.1.278")
	if _, err := triageledger.MarkDispatched(context.Background(), r.store, "claude", []string{"2.1.278"}, "worker"); err != nil {
		t.Fatal(err)
	}
	code, body := r.do(t, s9User(), postDispatched, "/api/release-triage/dispatched", map[string]any{"kind": "claude", "versions": []string{"2.1.277", "2.1.278"}, "bot_id": "next"})
	if code != http.StatusConflict || body["reason"] != "not_pending" || body["version"] != "2.1.278" {
		t.Fatalf("got %d %v, want a 409 not_pending naming 2.1.278", code, body)
	}
	row := s9Row(t, r, "2.1.277")
	if row.Status != triageledger.StatusPending || row.DispatchGen != 0 {
		t.Fatalf("2.1.277 moved to %s gen %d; the whole batch must write nothing", row.Status, row.DispatchGen)
	}
}

func TestS9DuplicateVersionsInOneDispatchAreMarkedOnce(t *testing.T) {
	r := s9New(t)
	r.seed(t, "2.1.277")
	code, body := r.do(t, s9User(), postDispatched, "/api/release-triage/dispatched", map[string]any{"kind": "claude", "versions": []string{"2.1.277", "v2.1.277"}, "bot_id": "worker"})
	if code != http.StatusOK || body["dispatched"] != float64(1) {
		t.Fatalf("got %d %v, want one dispatched version", code, body)
	}
	row := s9Row(t, r, "2.1.277")
	if row.Status != triageledger.StatusDispatched || row.DispatchGen != 1 {
		t.Fatalf("status %s gen %d, want dispatched at gen 1", row.Status, row.DispatchGen)
	}
}

func TestS9VerdictsGoThroughTheRealDBAndStayLedgerOnlyByDefault(t *testing.T) {
	r := s9New(t)
	entries := r.seed(t, "2.1.277")
	s9Dispatch(t, r, "worker", "2.1.277")

	partial := s9Body("2.1.277", entries, "none", nil, nil)
	partial["verdicts"] = partial["verdicts"].([]map[string]any)[:len(s9Judged(entries))-1]
	if code, _ := s9Verdict(t, r, s9User(), partial); code != http.StatusBadRequest {
		t.Fatalf("a partial verdict set got %d, want 400", code)
	}
	if st := s9Row(t, r, "2.1.277").Status; st != triageledger.StatusDispatched {
		t.Fatalf("status after the partial set = %s, want dispatched", st)
	}

	code, out := s9Verdict(t, r, s9User(), s9Body("2.1.277", entries, "guard", nil, s9Issue(entries, nil)))
	if code != http.StatusOK || out["status"] != "judged" {
		t.Fatalf("got %d %v, want judged", code, out)
	}
	if out["publish_enabled"] != false || out["publish"] != nil {
		t.Fatalf("publish is off by default and must not run: %v", out)
	}
	if code, _ := s9Verdict(t, r, s9User(), s9Body("v2.1.277", entries, "guard", nil, s9Issue(entries, nil))); code != http.StatusConflict {
		t.Fatalf("a second submission got %d, want 409", code)
	}

	code, out = r.do(t, s9User(), postPublish, "/api/release-triage/publish", map[string]any{})
	if code != http.StatusOK || out["publish_enabled"] != false {
		t.Fatalf("publish got %d %v, want publish_enabled false", code, out)
	}
}

func TestS9ThePublishFiltersAreNormalisedAndABadKindIsRejected(t *testing.T) {
	r := s9New(t)
	entries := r.seed(t, "2.1.277")
	if code, out := s9Verdict(t, r, s9User(), s9Body("2.1.277", entries, "guard", nil, s9Issue(entries, nil))); code != http.StatusOK {
		t.Fatalf("judging got %d %v", code, out)
	}
	if st := s9Row(t, r, "2.1.277").Status; st != triageledger.StatusJudged {
		t.Fatalf("status = %s, want judged", st)
	}

	code, out := r.do(t, s9User(), postPublish, "/api/release-triage/publish", map[string]any{"version": "v2.1.277"})
	results, _ := out["results"].([]any)
	if code != http.StatusOK || len(results) != 1 {
		t.Fatalf("v2.1.277 must match 2.1.277: %d %v", code, out)
	}
	if first, _ := results[0].(map[string]any); first["version"] != "2.1.277" {
		t.Fatalf("matched row = %v, want 2.1.277", first)
	}
	code, out = r.do(t, s9User(), postPublish, "/api/release-triage/publish", map[string]any{"version": "v2.1.277", "dry_run": true})
	if code != http.StatusOK {
		t.Fatalf("dry run got %d %v", code, out)
	}
	if versions, _ := out["versions"].([]any); len(versions) != 1 {
		t.Fatalf("dry run versions = %v, want one", out["versions"])
	}
	for _, bad := range []map[string]any{
		{"version": "不是版本"},
		{"kind": "codx"},
		{"kind": "codx", "dry_run": true},
	} {
		if code, out := r.do(t, s9User(), postPublish, "/api/release-triage/publish", bad); code != http.StatusBadRequest {
			t.Fatalf("publish %v got %d %v, want 400", bad, code, out)
		}
	}
}

func TestS9DuplicateOfMustNameAReleaseTriageIssueTheLedgerKnows(t *testing.T) {
	r := s9New(t)
	entries := r.seed(t, "2.1.277")
	code, out := s9Verdict(t, r, s9User(), s9Body("2.1.277", entries, "guard", nil, s9Issue(entries, 9999)))
	if code != http.StatusBadRequest {
		t.Fatalf("an unknown duplicate_of got %d %v, want 400", code, out)
	}
	if problems, _ := json.Marshal(out["problems"]); !bytes.Contains(problems, []byte("9999")) {
		t.Fatalf("the refusal does not name 9999: %v", out)
	}
	if st := s9Row(t, r, "2.1.277").Status; st != triageledger.StatusPending {
		t.Fatalf("status after the refusal = %s, want pending", st)
	}

	other := entries[:1]
	if _, err := triageledger.InsertVersion(context.Background(), r.store, "claude", "2.1.276", other); err != nil {
		t.Fatal(err)
	}
	r.exec(t, `UPDATE release_triage SET issue_numbers_json = ? WHERE kind = 'claude' AND version = '2.1.276'`,
		`[{"marker":"claude@2.1.276#comment","entry_ids":["x"],"number":555,"url":"","created_at":"2026-09-01T00:00:00.000Z","comment":true},`+
			`{"marker":"claude@2.1.276#x","entry_ids":["x"],"number":123,"url":"u","created_at":"2026-09-01T00:00:00.000Z","comment":false}]`)
	if code, out := s9Verdict(t, r, s9User(), s9Body("2.1.277", entries, "guard", nil, s9Issue(entries, 555))); code != http.StatusBadRequest {
		t.Fatalf("a comment-only record as duplicate_of got %d %v, want 400", code, out)
	}
	if st := s9Row(t, r, "2.1.277").Status; st != triageledger.StatusPending {
		t.Fatalf("status = %s, want pending", st)
	}
	if code, out := s9Verdict(t, r, s9User(), s9Body("2.1.277", entries, "guard", nil, s9Issue(entries, 123))); code != http.StatusOK || out["status"] != "judged" {
		t.Fatalf("a known issue got %d %v, want judged", code, out)
	}
}

func TestS9HerdrCannotBeDispatchedOrWritten(t *testing.T) {
	r := s9New(t)
	code, out := r.do(t, s9User(), postDispatched, "/api/release-triage/dispatched", map[string]any{"kind": "herdr", "versions": []string{"0.9.3"}, "bot_id": "worker"})
	if code != http.StatusBadRequest {
		t.Fatalf("herdr dispatch got %d %v, want 400", code, out)
	}
	if code, out := s9Verdict(t, r, s9User(), map[string]any{"kind": "herdr", "version": "0.9.3", "verdicts": []any{}, "issues": []any{}}); code != http.StatusBadRequest {
		t.Fatalf("herdr verdict got %d %v, want 400", code, out)
	}
}

func TestS9AStateChangeDuringValidationIsStillA409AndWritesNothing(t *testing.T) {
	r := s9New(t)
	entries := r.seed(t, "2.1.277")
	r.exec(t, "CREATE TRIGGER hold_release_triage BEFORE UPDATE ON release_triage BEGIN SELECT RAISE(IGNORE); END")
	code, out := s9Verdict(t, r, s9User(), s9Body("2.1.277", entries, "none", nil, nil))
	if code != http.StatusConflict || out["error"] != "conflict" || out["reason"] != "not_awaiting_verdict" {
		t.Fatalf("got %d %v, want the documented 409 not_awaiting_verdict", code, out)
	}
	row := s9Row(t, r, "2.1.277")
	if row.Status != triageledger.StatusPending || len(row.Verdicts) != 0 && string(row.Verdicts) != "null" {
		t.Fatalf("a refused save left status %s verdicts %s", row.Status, row.Verdicts)
	}
}

func TestS9OnlyTheAssignedBotOrItsChildCanSubmitTheCurrentGeneration(t *testing.T) {
	r := s9New(t)
	entries := r.seed(t, "2.1.277")
	s9Dispatch(t, r, "worker", "2.1.277")
	none := s9Body("2.1.277", entries, "none", nil, nil)

	for _, gen := range []*int64{nil, s9Gen(1)} {
		code, out := s9Verdict(t, r, s9Bot("stranger"), s9Body("2.1.277", entries, "none", gen, nil))
		if code != http.StatusForbidden || out["reason"] != "not_assigned" {
			t.Fatalf("a stranger got %d %v, want 403 not_assigned", code, out)
		}
	}
	if st := s9Row(t, r, "2.1.277").Status; st != triageledger.StatusDispatched {
		t.Fatalf("status after the stranger = %s, want dispatched", st)
	}
	if code, out := s9Verdict(t, r, s9Bot("worker"), none); code != http.StatusForbidden || out["reason"] != "dispatch_gen_required" {
		t.Fatalf("the bound bot without a generation got %d %v, want 403 dispatch_gen_required", code, out)
	}
	if code, out := s9Verdict(t, r, s9Bot("child"), s9Body("2.1.277", entries, "none", s9Gen(0), nil)); code != http.StatusConflict || out["reason"] != "stale_assignment" {
		t.Fatalf("a stale generation got %d %v, want 409 stale_assignment", code, out)
	}
	code, out := s9Verdict(t, r, s9Bot("child"), s9Body("2.1.277", entries, "none", s9Gen(1), nil))
	if code != http.StatusOK || out["status"] != "empty" {
		t.Fatalf("the child at the current generation got %d %v, want empty", code, out)
	}
	if st := s9Row(t, r, "2.1.277").Status; st != triageledger.StatusEmpty {
		t.Fatalf("status = %s, want empty", st)
	}
}

func TestS9ASupersededAssignmentCannotOverwriteANewerDispatch(t *testing.T) {
	r := s9New(t)
	entries := r.seed(t, "2.1.277")
	s9Dispatch(t, r, "worker", "2.1.277")
	r.exec(t, "UPDATE release_triage SET status = 'pending' WHERE kind = 'claude' AND version = '2.1.277'")
	s9Dispatch(t, r, "next", "2.1.277")
	row := s9Row(t, r, "2.1.277")
	if row.AssignedBotID == nil || *row.AssignedBotID != "next" || row.DispatchGen != 2 {
		t.Fatalf("assigned %v gen %d, want next at gen 2", row.AssignedBotID, row.DispatchGen)
	}

	if code, out := s9Verdict(t, r, s9Bot("worker"), s9Body("2.1.277", entries, "none", s9Gen(1), nil)); code != http.StatusForbidden {
		t.Fatalf("the superseded bot got %d %v, want 403", code, out)
	}
	if st := s9Row(t, r, "2.1.277").Status; st != triageledger.StatusDispatched {
		t.Fatalf("status = %s, want dispatched", st)
	}

	r.exec(t, "UPDATE release_triage SET status = 'pending' WHERE kind = 'claude' AND version = '2.1.277'")
	s9Dispatch(t, r, "next", "2.1.277")
	if code, out := s9Verdict(t, r, s9Bot("next"), s9Body("2.1.277", entries, "none", s9Gen(2), nil)); code != http.StatusConflict || out["reason"] != "stale_assignment" {
		t.Fatalf("the old generation got %d %v, want 409 stale_assignment", code, out)
	}
	if code, out := s9Verdict(t, r, s9Bot("next"), s9Body("2.1.277", entries, "none", s9Gen(3), nil)); code != http.StatusOK || out["status"] != "empty" {
		t.Fatalf("the current generation got %d %v, want empty", code, out)
	}
}

func TestS9ARegisteredAGMRoleBotSubmitsLikeTheUserUntilTheRoleIsGone(t *testing.T) {
	r := s9New(t)
	entries277 := r.seed(t, "2.1.277")
	entries278 := r.seed(t, "2.1.278")
	s9Dispatch(t, r, "held", "2.1.277")
	r.exec(t, "INSERT INTO supervisor_roles (role, bot_id, project_id, cwd, created_at, updated_at) VALUES ('responder', 'responder', 'p1', '/tmp', '2026-12-12T00:00:00.000Z', '2026-12-12T00:00:00.000Z')")

	if code, out := s9Verdict(t, r, s9Bot("responder"), s9Body("2.1.278", entries278, "none", nil, nil)); code != http.StatusOK || out["status"] != "empty" {
		t.Fatalf("the role bot on an undispatched version got %d %v, want empty", code, out)
	}

	r.exec(t, "UPDATE supervisor_roles SET bot_id = NULL WHERE role = 'responder'")
	if code, out := s9Verdict(t, r, s9Bot("responder"), s9Body("2.1.277", entries277, "none", s9Gen(1), nil)); code != http.StatusForbidden || out["reason"] != "not_assigned" {
		t.Fatalf("without the role, another bot's version got %d %v, want 403 not_assigned", code, out)
	}
	if st := s9Row(t, r, "2.1.277").Status; st != triageledger.StatusDispatched {
		t.Fatalf("status = %s, want dispatched", st)
	}
}

func TestS9DispatchMustNameAnExistingBot(t *testing.T) {
	r := s9New(t)
	r.seed(t, "2.1.277")
	code, out := r.do(t, s9User(), postDispatched, "/api/release-triage/dispatched", map[string]any{"kind": "claude", "versions": []string{"2.1.277"}, "bot_id": "no-such-bot"})
	if code != http.StatusBadRequest {
		t.Fatalf("got %d %v, want 400", code, out)
	}
	if st := s9Row(t, r, "2.1.277").Status; st != triageledger.StatusPending {
		t.Fatalf("status = %s, want pending: an unknown bot must not record an unanswered assignment", st)
	}
}
