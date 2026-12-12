package aiapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/changelog"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/changelogtext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

type triageConfig struct{ cfg config.Config }

func (c triageConfig) Get() (config.Config, error) { return c.cfg, nil }
func (c triageConfig) Update(context.Context, func(*config.Config) error) error {
	return errors.New("unused")
}

type triageKeys struct{ err error }

func (k triageKeys) ReadKey(context.Context, string) (string, error) { return "key", k.err }

type countingModel struct {
	mu    sync.Mutex
	calls []string
	hold  chan struct{}
}

var (
	promptVersion = regexp.MustCompile(`版本 ([0-9.]+)。`)
	promptEntryID = regexp.MustCompile(`"id": "([^"]+)"`)
)

func (*countingModel) Enabled(context.Context) bool { return true }

func (m *countingModel) Call(_ context.Context, _, prompt string, _ map[string]any, _ int) (releasetriage.ModelReply, *releasetriage.ModelFail) {
	m.mu.Lock()
	m.calls = append(m.calls, promptVersion.FindStringSubmatch(prompt)[1])
	m.mu.Unlock()
	if m.hold != nil {
		<-m.hold
	}
	var verdicts []string
	for _, id := range promptEntryID.FindAllStringSubmatch(prompt, -1) {
		verdicts = append(verdicts, `{"entry_id":"`+id[1]+`","verdict":"none","reason":"unrelated","module":""}`)
	}
	return releasetriage.ModelReply{Text: `{"verdicts":[` + strings.Join(verdicts, ",") + `],"issues":[],"binary_notes":""}`, Model: "test-model"}, nil
}

func (m *countingModel) versions() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

type refusedGh struct{ t *testing.T }

func (refusedGh) PortMode() ports.Mode { return ports.ModeLive }
func (g refusedGh) Run(context.Context, string, []string) (string, error) {
	g.t.Error("gh must not run")
	return "", errors.New("refused")
}

type triageRig struct {
	rt       *Runtime
	store    *db.CoreStore
	model    *countingModel
	gap      string
	lookups  int
	upstream []string
	found    changelog.Reply
	jobs     []func(context.Context)
}

const (
	entriesJSON = `[{"id":"e1","text":"Something changed","bucket":"unmatched","categories":[],"rules":[]}]`
	entryLine   = "- Something nobody has a rule for changed shape\n"
)

func seedTriage(version, status, verdicts string) string {
	doc := "NULL"
	if verdicts != "" {
		doc = "'" + verdicts + "'"
	}
	return "INSERT INTO release_triage (kind, version, status, entries_json, verdicts_json, assigned_bot_id, dispatch_gen, created_at, updated_at) VALUES ('codex','" +
		version + "','" + status + "','" + entriesJSON + "'," + doc + ",'b1',3,'2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z');"
}

func newTriageRig(t *testing.T, seed string, versions ...string) *triageRig {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	g := &triageRig{store: store, model: &countingModel{}}
	for _, v := range versions {
		g.found.Sections = append(g.found.Sections, changelog.Section{Version: v, Body: entryLine})
	}
	cfg := config.DefaultConfig()
	on := true
	cfg.ClaudeAPI.Enabled = true
	cfg.ClaudeAPI.Groups = map[string]config.ClaudeAPIUseCfg{"changelog_analysis": {Enabled: &on}}
	cfg.ChangelogTranslate.Enabled, cfg.ChangelogTranslate.Auto = true, true
	service := releasetriage.New(releasetriage.Options{
		Store: store, Config: func() (config.Config, error) { return cfg, nil }, Gh: refusedGh{t},
		Emit: func(string, map[string]any) {}, Model: g.model, Gap: func() string { return g.gap },
	})
	spawn := func(run func(context.Context)) { g.jobs = append(g.jobs, run) }
	g.rt = &Runtime{
		Config: triageConfig{cfg}, Keys: triageKeys{},
		Changelog: &changelogtext.Service{Spawn: spawn},
		Review: &Review{
			Store: store,
			Lookup: func(_ context.Context, _, _, _, _ string) changelog.Reply {
				g.lookups++
				return g.found
			},
			Behind: func(string, string) (string, bool) { return "", false },
			Triage: &Triage{Service: service, Spawn: spawn},
		},
	}
	current.Store(g.rt)
	t.Cleanup(Reset)
	deps.Configure(deps.Deps{Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := new(strings.Builder)
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		raw.Write(buf[:n])
		g.upstream = append(g.upstream, r.Method+" "+r.URL.Path+" "+raw.String())
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	return g
}

func (g *triageRig) drain(ctx context.Context) {
	for len(g.jobs) > 0 {
		run := g.jobs[0]
		g.jobs = g.jobs[1:]
		run(ctx)
	}
}

func (g *triageRig) ledger(t *testing.T) []string {
	t.Helper()
	var out []string
	err := g.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(t.Context(), "SELECT version, status, entries_json, verdicts_json, assigned_bot_id, dispatch_gen, updated_at FROM release_triage ORDER BY version")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var version, status, entries, at string
			var verdicts, bot sql.NullString
			var gen int64
			if err := rows.Scan(&version, &status, &entries, &verdicts, &bot, &gen, &at); err != nil {
				return err
			}
			out = append(out, strings.Join([]string{version, status, entries, verdicts.String, bot.String, at}, "|"))
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (g *triageRig) post(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/claude-update/review", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	serve(postReview).ServeHTTP(w, r)
	return w
}

func TestManualTriageIsLeftToRustWholeWhenThisProcessMayNotAnalyse(t *testing.T) {
	g := newTriageRig(t, seedTriage("1.0.0", "pending", ""), "1.0.0", "1.0.1")
	g.gap = "ports are not live"
	before := g.ledger(t)
	const body = `{"kind":"codex","to":"1.0.1"}`
	if w := g.post(t, body); w.Code != http.StatusTeapot {
		t.Fatalf("got %d %s, want the Rust answer", w.Code, w.Body)
	}
	if !reflect.DeepEqual(g.upstream, []string{"POST /api/claude-update/review " + body}) {
		t.Fatalf("Rust received %q, want the whole request once", g.upstream)
	}
	if g.lookups != 0 || len(g.jobs) != 0 || len(g.model.versions()) != 0 {
		t.Fatalf("lookups %d, jobs %d, model calls %v; want none", g.lookups, len(g.jobs), g.model.versions())
	}
	if after := g.ledger(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("ledger changed: %v -> %v", before, after)
	}
}

func TestALedgerRowAloneStillLeavesTheAnalysisToRust(t *testing.T) {
	g := newTriageRig(t, seedTriage("1.0.0", "failed", ""), "1.0.0")
	g.rt.Keys = triageKeys{err: errors.New("no key")}
	g.gap = "ports are not live"
	before := g.ledger(t)
	if w := g.post(t, `{"kind":"codex","to":"1.0.0"}`); w.Code != http.StatusTeapot || len(g.upstream) != 1 {
		t.Fatalf("got %d, Rust calls %v", w.Code, g.upstream)
	}
	if after := g.ledger(t); !reflect.DeepEqual(after, before) || len(g.jobs) != 0 {
		t.Fatalf("ledger %v -> %v, jobs %d", before, after, len(g.jobs))
	}
}

func TestTheDetectedVersionKickDoesNothingWhenThisProcessMayNotAnalyse(t *testing.T) {
	event := map[string]any{"notify": "update", "kind": "codex", "target_version": "1.0.1", "hosts": []any{map[string]any{"installed_version": "1.0.0"}}}
	for _, gap := range []string{"ports are not live", ""} {
		g := newTriageRig(t, "", "1.0.1")
		g.gap = gap
		KickDetected(t.Context(), event)
		if len(g.jobs) == 0 {
			t.Fatal("the kick scheduled nothing")
		}
		g.jobs = g.jobs[:1]
		g.drain(t.Context())
		want := []string(nil)
		if gap == "" {
			want = []string{"1.0.1"}
		}
		if got := g.model.versions(); !slices.Equal(got, want) || (len(g.ledger(t)) != 0) != (gap == "") || len(g.upstream) != 0 {
			t.Fatalf("gap %q: model calls %v, ledger %v, Rust calls %v", gap, got, g.ledger(t), g.upstream)
		}
	}
}

func TestOnlyPendingRowsAndManualRetriesReachTheModel(t *testing.T) {
	const api, bot = `{"verdicts":[],"issues":[],"analysis":{"source":"api","error":"x"}}`, `{"verdicts":[],"issues":[]}`
	seed := seedTriage("1.0.1", "pending", "") + seedTriage("1.0.2", "failed", api) + seedTriage("1.0.3", "failed", bot) +
		seedTriage("1.0.4", "dispatched", "") + seedTriage("1.0.5", "judged", bot) + seedTriage("1.0.6", "published", bot) + seedTriage("1.0.7", "empty", bot)
	for name, c := range map[string]struct {
		body     string
		analysed []string
	}{
		"asked by the user": {`{"kind":"codex","to":"1.0.7"}`, []string{"1.0.1", "1.0.2"}},
		"automatic":         {`{"kind":"codex","to":"1.0.7","auto":true}`, []string{"1.0.1"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newTriageRig(t, seed, "1.0.7", "1.0.6", "1.0.5", "1.0.4", "1.0.3", "1.0.2", "1.0.1")
			before := g.ledger(t)
			if w := g.post(t, c.body); w.Code != http.StatusOK {
				t.Fatalf("got %d %s", w.Code, w.Body)
			}
			g.drain(t.Context())
			if got := g.model.versions(); !slices.Equal(got, c.analysed) {
				t.Fatalf("model saw %v, want %v", got, c.analysed)
			}
			after := g.ledger(t)
			for i, row := range before {
				version, _, _ := strings.Cut(row, "|")
				if changed := after[i] != row; changed != slices.Contains(c.analysed, version) {
					t.Errorf("%s changed = %v\nbefore %s\nafter  %s", version, changed, row, after[i])
				}
			}
		})
	}
}

func TestManualAndScheduledTriageShareOnePaidCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newTriageRig(t, "", "1.0.1")
		g.model.hold = make(chan struct{})
		if w := g.post(t, `{"kind":"codex","to":"1.0.1"}`); w.Code != http.StatusOK || len(g.jobs) != 1 {
			t.Fatalf("got %d %s, jobs %d", w.Code, w.Body, len(g.jobs))
		}
		manual, scheduled := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(manual)
			g.drain(context.WithoutCancel(t.Context()))
		}()
		synctest.Wait()
		if n := len(g.model.versions()); n != 1 {
			t.Fatalf("model calls before the schedule = %d, want 1", n)
		}
		var out map[string]any
		var err error
		go func() {
			defer close(scheduled)
			out, err = g.rt.Review.Triage.Service.RunAuto(context.WithoutCancel(t.Context()), "codex", []string{"1.0.1"}, nil)
		}()
		synctest.Wait()
		calls := len(g.model.versions())
		close(g.model.hold)
		<-manual
		<-scheduled
		if calls != 1 || len(g.model.versions()) != 1 {
			t.Fatalf("model calls = %d while held, %d at the end; want one paid call", calls, len(g.model.versions()))
		}
		if err != nil {
			t.Fatal(err)
		}
		result := out["results"].([]any)[0].(map[string]any)
		if result["outcome"] != "skipped" {
			t.Fatalf("the second caller got %v, want skipped", result)
		}
		row, err := triageledger.Get(t.Context(), g.store, "codex", "1.0.1")
		if err != nil || row == nil || row.Status != triageledger.StatusEmpty {
			t.Fatalf("row = %+v, %v; want the first verdict kept", row, err)
		}
	})
}
