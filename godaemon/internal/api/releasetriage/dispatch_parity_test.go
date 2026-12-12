package releasetriage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c1"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const dispatchVersion = "2.1.277"
const otherDispatchVersion = "2.1.278"

type dispatchRig struct {
	store        *db.CoreStore
	routes       http.Handler
	healthChecks int
	gh           *dispatchGh
}

type dispatchGh struct{ calls, want [][]string }

func (*dispatchGh) PortMode() ports.Mode { return ports.ModeReplay }
func (g *dispatchGh) Run(_ context.Context, program string, args []string) (string, error) {
	g.calls = append(g.calls, append([]string{program}, args...))
	return "", errors.New("fake gh is logged out")
}

func dispatchFixture(t *testing.T, extra string) *dispatchRig {
	t.Helper()
	t.Setenv(deps.P2GroupsEnv, Group)
	store, path := testdb.ShadowStore(t, `
 INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp/p','p','2026-01-01');
 INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,parent_bot_id,deleted_at) VALUES
 ('worker','p','worker','claude','token-worker','2026-01-01',NULL,NULL),
 ('child','p','child','claude','token-child','2026-01-01','worker',NULL),
 ('other','p','other','claude','token-other','2026-01-01',NULL,NULL),
 ('deleted','p','deleted','claude','token-deleted','2026-01-01',NULL,'2026-01-02');
 INSERT INTO supervisors (id,bot_id,created_at,updated_at) VALUES ('AGM',NULL,'2026-01-01','2026-01-01');
 INSERT INTO supervisor_roles (role,bot_id,created_at,updated_at) VALUES ('responder',NULL,'2026-01-01','2026-01-01');
 INSERT INTO release_triage (kind,version,status,entries_json,created_at,updated_at) VALUES
 ('claude','2.1.277','pending','[{"id":"e1","text":"hook","bucket":"kept","categories":[],"rules":[]},{"id":"e2","text":"plain","bucket":"unmatched","categories":[],"rules":[]}]','2026-01-01','2026-01-01'),
 ('claude','2.1.278','pending','[{"id":"e1","text":"hook","bucket":"kept","categories":[],"rules":[]},{"id":"e2","text":"plain","bucket":"unmatched","categories":[],"rules":[]}]','2026-01-01','2026-01-01');
 `+extra)
	ro, err := db.Open(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	gh, model := &dispatchGh{}, &watchedModel{}
	Configure(releasetriage.New(releasetriage.Options{
		Store: store, Config: func() (config.Config, error) { return config.DefaultConfig(), nil }, Gh: gh,
		Model: model, Gap: func() string { return "" }, Emit: func(string, map[string]any) {},
	}))
	t.Cleanup(Reset)
	t.Cleanup(func() {
		if !reflect.DeepEqual(gh.calls, gh.want) || model.asked+model.called != 0 {
			t.Errorf("unexpected external calls: gh %v (want %v), model asked %d called %d", gh.calls, gh.want, model.asked, model.called)
		}
	})
	g := &dispatchRig{store: store, gh: gh}
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/healthz" && r.Body == http.NoBody && len(r.Header) == 0 {
			g.healthChecks++
			w.WriteHeader(http.StatusOK)
			return
		}
		t.Errorf("unexpected upstream call: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	})
	deps.Configure(deps.Deps{DB: ro, DataDir: filepath.Dir(path), UIToken: auth.Fixed("dispatch-test-user-token"), Upstream: upstream})
	t.Cleanup(deps.Reset)
	g.routes = routes.Handler(upstream)
	return g
}

func (g *dispatchRig) call(t *testing.T, method, endpoint, bot string, body any, status int) map[string]any {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), method, "/api/release-triage"+endpoint, strings.NewReader(string(raw)))
	req.Host = "127.0.0.1"
	req.Header.Set("Content-Type", "application/json")
	if bot == "" {
		req.Header.Set("X-AM-Token", "dispatch-test-user-token")
	} else {
		req.Header.Set("X-AM-Bot-Id", bot)
		req.Header.Set("X-AM-Bot-Token", "token-"+bot)
	}
	w := httptest.NewRecorder()
	before := g.healthChecks
	g.routes.ServeHTTP(w, req)
	wantChecks := 0
	if method == http.MethodPost {
		wantChecks = 1
	}
	if g.healthChecks-before != wantChecks {
		t.Fatalf("readiness probes = %d, want %d", g.healthChecks-before, wantChecks)
	}
	if w.Code != status {
		t.Fatalf("%s %s by %q: %d %s, want %d", method, endpoint, bot, w.Code, w.Body, status)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func (g *dispatchRig) row(t *testing.T, version string) triageledger.Row {
	t.Helper()
	row, err := triageledger.Get(t.Context(), g.store, "claude", version)
	if err != nil || row == nil {
		t.Fatalf("row %s: %v, %v", version, row, err)
	}
	return *row
}
func (g *dispatchRig) exec(t *testing.T, sql string) {
	t.Helper()
	err := g.store.Write(t.Context(), func(q db.CoreConn) error { _, err := q.ExecContext(t.Context(), sql); return err })
	if err != nil {
		t.Fatal(err)
	}
}
func (g *dispatchRig) dispatch(t *testing.T, bot string, versions ...string) {
	t.Helper()
	body := g.call(t, http.MethodPost, "/dispatched", "", dispatchedIn{Kind: "claude", Versions: versions, BotID: bot}, 200)
	if body["dispatched"] != float64(1) || body["bot_id"] != bot {
		t.Fatalf("dispatch = %v", body)
	}
}
func dispatchSubmission(version string, gen *int64) triageledger.Submission {
	return triageledger.Submission{Kind: "claude", Version: version, DispatchGen: gen, Verdicts: []triageledger.EntryVerdict{{EntryID: "e1", Verdict: "none", Reason: "r", Module: "m"}, {EntryID: "e2", Verdict: "none", Reason: "r", Module: "m"}}, Issues: []triageledger.Proposal{}}
}
func intGen(v int64) *int64 { return &v }
func (g *dispatchRig) rejects(t *testing.T, bot string, sub triageledger.Submission, status int, reason string) {
	t.Helper()
	before := g.row(t, strings.TrimPrefix(sub.Version, "v"))
	out := g.call(t, http.MethodPost, "/verdicts", bot, sub, status)
	if status == http.StatusConflict && out["error"] != "conflict" {
		t.Fatalf("conflict body = %v", out)
	}
	if reason != "" && out["reason"] != reason {
		t.Fatalf("rejection = %v, want %s", out, reason)
	}
	after := g.row(t, strings.TrimPrefix(sub.Version, "v"))
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("rejected verdict changed the row: before %+v, after %+v", before, after)
	}
}
func (g *dispatchRig) reads(t *testing.T, bot string, want map[string]float64) {
	t.Helper()
	out := g.call(t, http.MethodGet, "?kind=claude", bot, nil, 200)
	rows, ok := out["rows"].([]any)
	if !ok || len(rows) != len(want) {
		t.Fatalf("rows = %v, want %v", out, want)
	}
	got := map[string]float64{}
	for _, v := range rows {
		row := v.(map[string]any)
		got[row["version"].(string)] = row["dispatch_gen"].(float64)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
}

func TestDispatchingANonPendingVersionRejectsTheWholeBatch(t *testing.T) {
	g := dispatchFixture(t, "")
	g.dispatch(t, "worker", otherDispatchVersion)
	first, second := g.row(t, dispatchVersion), g.row(t, otherDispatchVersion)
	out := g.call(t, http.MethodPost, "/dispatched", "", dispatchedIn{Kind: "claude", Versions: []string{dispatchVersion, otherDispatchVersion}, BotID: "worker"}, 409)
	if out["reason"] != "not_pending" || out["version"] != otherDispatchVersion || !reflect.DeepEqual(first, g.row(t, dispatchVersion)) || !reflect.DeepEqual(second, g.row(t, otherDispatchVersion)) {
		t.Fatalf("batch changed a row or produced a wrong conflict: %v", out)
	}
}

func TestDuplicateVersionsInOneDispatchAreMarkedOnce(t *testing.T) {
	g := dispatchFixture(t, "")
	g.dispatch(t, "worker", dispatchVersion, "v"+dispatchVersion)
	if row := g.row(t, dispatchVersion); row.Status != "dispatched" || row.DispatchGen != 1 {
		t.Fatalf("row = %+v", row)
	}
}

func TestValidatedVerdictsStayInTheLedgerWhenPublishingIsOff(t *testing.T) {
	g := dispatchFixture(t, "")
	g.dispatch(t, "worker", dispatchVersion)
	sub := dispatchSubmission(dispatchVersion, nil)
	complete := sub.Verdicts
	sub.Verdicts = complete[:1]
	g.rejects(t, "", sub, 400, "")
	sub.Verdicts = complete
	sub.Version = "v" + dispatchVersion
	sub.Verdicts[0].Verdict = "guard"
	sub.Issues = []triageledger.Proposal{{EntryIDs: []string{"e1"}, Title: "t", Goal: "g", Suggestion: "s", Acceptance: "a"}}
	out := g.call(t, http.MethodPost, "/verdicts", "", sub, 200)
	row := g.row(t, dispatchVersion)
	if out["status"] != "judged" || out["publish_enabled"] != false || out["publish"] != nil || row.Status != "judged" || len(row.Entries) != 2 || !strings.Contains(string(row.Verdicts), `"triage":"guard"`) {
		t.Fatalf("result = %v, row = %+v, verdicts = %s", out, row, row.Verdicts)
	}
	g.rejects(t, "", sub, 409, "not_awaiting_verdict")
}

func TestOnlyAnIssueCreatedByReleaseTriageCanBeADuplicate(t *testing.T) {
	g := dispatchFixture(t, `UPDATE release_triage SET issue_numbers_json='[{"marker":"comment","entry_ids":["e1"],"number":555,"url":"","created_at":"2026-01-01","comment":true},{"marker":"issue","entry_ids":["e1"],"number":123,"url":"u","created_at":"2026-01-01","comment":false}]' WHERE version='2.1.278';`)
	sub := dispatchSubmission(dispatchVersion, nil)
	sub.Verdicts[0].Verdict = "guard"
	sub.Issues = []triageledger.Proposal{{EntryIDs: []string{"e1"}, Title: "t", Goal: "g", Suggestion: "s", Acceptance: "a"}}
	for _, id := range []int64{9999, 555} {
		sub.Issues[0].DuplicateOf = &id
		g.rejects(t, "", sub, 400, "")
	}
	sub.Issues[0].DuplicateOf = intGen(123)
	if out := g.call(t, http.MethodPost, "/verdicts", "", sub, 200); out["status"] != "judged" {
		t.Fatalf("result = %v", out)
	}
}

func TestHerdrCanReadAnEmptyLedgerButCannotBeDispatched(t *testing.T) {
	g := dispatchFixture(t, "")
	out := g.call(t, http.MethodGet, "?kind=herdr", "", nil, 200)
	if !reflect.DeepEqual(out["rows"], []any{}) {
		t.Fatalf("herdr rows = %v", out)
	}
	before := g.row(t, dispatchVersion)
	g.call(t, http.MethodPost, "/dispatched", "", dispatchedIn{Kind: "herdr", Versions: []string{dispatchVersion}, BotID: "worker"}, 400)
	if !reflect.DeepEqual(before, g.row(t, dispatchVersion)) {
		t.Fatal("herdr dispatch changed a row")
	}
}

func TestAWriteLostDuringValidationReturnsConflictWithoutChangingTheRow(t *testing.T) {
	g := dispatchFixture(t, `CREATE TRIGGER hold_release_triage BEFORE UPDATE ON release_triage BEGIN SELECT RAISE(IGNORE); END;`)
	g.rejects(t, "", dispatchSubmission(dispatchVersion, nil), 409, "not_awaiting_verdict")
}

func TestOnlyTheAssigneeAndItsChildCanSubmitTheCurrentGeneration(t *testing.T) {
	g := dispatchFixture(t, "")
	g.dispatch(t, "worker", dispatchVersion)
	g.dispatch(t, "worker", otherDispatchVersion)
	if row := g.row(t, dispatchVersion); row.AssignedBotID == nil || *row.AssignedBotID != "worker" || row.DispatchGen != 1 {
		t.Fatalf("row = %+v", row)
	}
	for _, gen := range []*int64{nil, intGen(1)} {
		g.rejects(t, "other", dispatchSubmission(dispatchVersion, gen), 403, "not_assigned")
	}
	g.rejects(t, "worker", dispatchSubmission(dispatchVersion, nil), 403, "dispatch_gen_required")
	g.rejects(t, "child", dispatchSubmission(dispatchVersion, intGen(0)), 409, "stale_assignment")
	for _, tc := range []struct{ bot, version string }{{"child", dispatchVersion}, {"worker", otherDispatchVersion}} {
		out := g.call(t, http.MethodPost, "/verdicts", tc.bot, dispatchSubmission(tc.version, intGen(1)), 200)
		if out["status"] != "empty" || g.row(t, tc.version).Status != "empty" {
			t.Fatalf("result = %v", out)
		}
	}
}

func TestAnOldAssignmentCannotOverwriteANewerDispatch(t *testing.T) {
	g := dispatchFixture(t, "")
	g.dispatch(t, "worker", dispatchVersion)
	reset := `UPDATE release_triage SET status='pending' WHERE version='2.1.277'`
	g.exec(t, reset)
	g.dispatch(t, "other", dispatchVersion)
	if row := g.row(t, dispatchVersion); row.AssignedBotID == nil || *row.AssignedBotID != "other" || row.DispatchGen != 2 {
		t.Fatalf("row = %+v", row)
	}
	g.rejects(t, "worker", dispatchSubmission(dispatchVersion, intGen(1)), 403, "not_assigned")
	g.reads(t, "worker", map[string]float64{})
	g.reads(t, "other", map[string]float64{dispatchVersion: 2})
	g.exec(t, reset)
	g.dispatch(t, "other", dispatchVersion)
	g.rejects(t, "other", dispatchSubmission(dispatchVersion, intGen(2)), 409, "stale_assignment")
	if out := g.call(t, http.MethodPost, "/verdicts", "other", dispatchSubmission(dispatchVersion, intGen(3)), 200); out["status"] != "empty" {
		t.Fatalf("result = %v", out)
	}
}

func TestABotReadsOnlyItsDispatchedRowsWhileAUserReadsAll(t *testing.T) {
	g := dispatchFixture(t, "")
	g.dispatch(t, "worker", dispatchVersion)
	g.dispatch(t, "other", otherDispatchVersion)
	for _, bot := range []string{"worker", "child"} {
		g.reads(t, bot, map[string]float64{dispatchVersion: 1})
	}
	g.reads(t, "", map[string]float64{dispatchVersion: 1, otherDispatchVersion: 1})
}

func TestAnAGMRoleGrantsReadAndSubmissionAccessUntilRevoked(t *testing.T) {
	g := dispatchFixture(t, `UPDATE supervisor_roles SET bot_id='other' WHERE role='responder';`)
	g.dispatch(t, "worker", dispatchVersion)
	g.reads(t, "other", map[string]float64{dispatchVersion: 1, otherDispatchVersion: 0})
	if out := g.call(t, http.MethodPost, "/verdicts", "other", dispatchSubmission(otherDispatchVersion, nil), 200); out["status"] != "empty" {
		t.Fatalf("result = %v", out)
	}
	g.exec(t, `UPDATE supervisor_roles SET bot_id=NULL WHERE role='responder'`)
	g.reads(t, "other", map[string]float64{})
	g.rejects(t, "other", dispatchSubmission(dispatchVersion, intGen(1)), 403, "not_assigned")
}

func TestDispatchRequiresAnExistingNonDeletedBot(t *testing.T) {
	g := dispatchFixture(t, "")
	for _, bot := range []string{"missing", "deleted"} {
		before := g.row(t, dispatchVersion)
		g.call(t, http.MethodPost, "/dispatched", "", dispatchedIn{Kind: "claude", Versions: []string{dispatchVersion}, BotID: bot}, 400)
		if !reflect.DeepEqual(before, g.row(t, dispatchVersion)) {
			t.Fatalf("bad bot %q changed the ledger", bot)
		}
	}
}

func TestPublishRouteNormalizesVersionAndRejectsUnsupportedFilters(t *testing.T) {
	g := dispatchFixture(t, `UPDATE release_triage SET status='judged' WHERE version='2.1.277';`)
	version := "v" + dispatchVersion
	before := g.row(t, dispatchVersion)
	out := g.call(t, http.MethodPost, "/publish", "", publishIn{Version: &version}, 200)
	results := out["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("publish results = %v, want exactly one version", results)
	}
	one := results[0].(map[string]any)
	if one["version"] != dispatchVersion || one["result"].(map[string]any)["outcome"] != "disabled" {
		t.Fatalf("publish result = %v", one)
	}
	g.gh.want = [][]string{{"gh", "auth", "status"}}
	dry := g.call(t, http.MethodPost, "/publish", "", publishIn{Version: &version, DryRun: true}, 200)
	if versions := dry["versions"].([]any); len(versions) != 1 || versions[0].(map[string]any)["version"] != dispatchVersion {
		t.Fatalf("dry-run versions = %v", versions)
	}
	invalid, kind := "no version", "codx"
	for _, in := range []publishIn{{Version: &invalid}, {Kind: &kind}, {Kind: &kind, DryRun: true}} {
		g.call(t, http.MethodPost, "/publish", "", in, 400)
	}
	if after := g.row(t, dispatchVersion); !reflect.DeepEqual(before, after) {
		t.Fatalf("filter and preflight changed ledger from %+v to %+v", before, after)
	}
}
