package releasetriage

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type watchedModel struct{ asked, called int }

func (m *watchedModel) Enabled(context.Context) bool { m.asked++; return true }

func (m *watchedModel) Call(context.Context, string, string, map[string]any, int) (releasetriage.ModelReply, *releasetriage.ModelFail) {
	m.called++
	return releasetriage.ModelReply{}, &releasetriage.ModelFail{Kind: "timeout", Detail: "1"}
}

type watchedGh struct{ runs int }

func (*watchedGh) PortMode() ports.Mode { return ports.ModeLive }
func (g *watchedGh) Run(context.Context, string, []string) (string, error) {
	g.runs++
	return "", errors.New("gh is not available here")
}

type ownershipRig struct {
	store     *db.CoreStore
	model     *watchedModel
	gh        *watchedGh
	unhandled *depstest.Unhandled
}

func newOwnershipRig(t *testing.T, gap string) *ownershipRig {
	t.Helper()
	store, _ := testdb.ShadowStore(t, `INSERT INTO release_triage (kind, version, status, entries_json, verdicts_json, created_at, updated_at) VALUES
		('codex','1.0.0','pending','[{"id":"e1","text":"Something changed","bucket":"unmatched","categories":[],"rules":[]}]',NULL,'2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z'),
		('codex','1.0.1','judged','[{"id":"e2","text":"Other","bucket":"unmatched","categories":[],"rules":[]}]','{"verdicts":[{"entry_id":"e2","verdict":"guard","reason":"r","module":"m"}],"issues":[{"entry_ids":["e2"],"title":"t","goal":"g","suggestion":"s","acceptance":"a","duplicate_of":null}]}','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z');`)
	g := &ownershipRig{store: store, model: &watchedModel{}, gh: &watchedGh{}}
	cfg := config.DefaultConfig()
	repo, gh := "owner/name", "/nonexistent/gh"
	cfg.ReleaseTriage.Publish, cfg.ReleaseTriage.Repo, cfg.ReleaseTriage.GhBin = true, &repo, &gh
	Configure(releasetriage.New(releasetriage.Options{
		Store: store, Config: func() (config.Config, error) { return cfg, nil }, Gh: g.gh,
		Emit: func(string, map[string]any) {}, Model: g.model, Gap: func() string { return gap },
	}))
	t.Cleanup(Reset)
	g.unhandled = depstest.Live(t, deps.Deps{})
	return g
}

func (g *ownershipRig) tables(t *testing.T) []string {
	t.Helper()
	var out []string
	err := g.store.Read(func(q db.CoreConn) error {
		for _, query := range []string{
			"SELECT json_array(version, status, verdicts_json, issue_numbers_json, attempts, publish_error, updated_at) FROM release_triage ORDER BY version",
			"SELECT json_array(kind, version, marker, action) FROM release_triage_publish_intents",
			"SELECT json_array(kind, version) FROM release_triage_issue_creates",
		} {
			rows, err := q.QueryContext(t.Context(), query)
			if err != nil {
				return err
			}
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					return errors.Join(err, rows.Close())
				}
				out = append(out, line)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

var triageWrites = map[string]struct {
	path, body string
	handler    http.HandlerFunc
}{
	"auto":       {"/api/release-triage/auto", `{"kind":"codex","versions":["1.0.0"]}`, postAuto},
	"check only": {"/api/release-triage/auto", `{"kind":"codex","versions":[],"check_only":true}`, postAuto},
	"verdicts":   {"/api/release-triage/verdicts", `{"kind":"codex","version":"1.0.0","verdicts":[{"entry_id":"e1","verdict":"none","reason":"r","module":""}],"issues":[]}`, postVerdicts},
	"publish":    {"/api/release-triage/publish", `{"kind":"codex"}`, postPublish},
	"dry run":    {"/api/release-triage/publish", `{"kind":"codex","dry_run":true}`, postPublish},
}

func TestEveryRouteThatCanAnalyseOrPublishAnswersNotWiredWhenThisProcessCannotAnalyse(t *testing.T) {
	for name, c := range triageWrites {
		t.Run(name, func(t *testing.T) {
			g := newOwnershipRig(t, "ports are not live")
			before := g.tables(t)
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, c.path, strings.NewReader(c.body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			c.handler(w, r)
			if w.Code != http.StatusServiceUnavailable || w.Body.String() != `{"error":"unavailable","reason":"live_not_wired"}` || len(g.unhandled.Seen()) != 0 {
				t.Fatalf("got %d %s, unhandled %q; want 503 live_not_wired from here", w.Code, w.Body, g.unhandled.Seen())
			}
			if g.model.asked+g.model.called+g.gh.runs != 0 {
				t.Fatalf("model asked %d called %d, gh runs %d; want none", g.model.asked, g.model.called, g.gh.runs)
			}
			if after := g.tables(t); !reflect.DeepEqual(after, before) {
				t.Fatalf("ledger changed:\n%v\n%v", before, after)
			}
		})
	}
}

func TestTheSameRoutesAreAnsweredHereWhenThisProcessOwnsTheAnalysis(t *testing.T) {
	for _, name := range []string{"auto", "check only", "publish"} {
		t.Run(name, func(t *testing.T) {
			c, g := triageWrites[name], newOwnershipRig(t, "")
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, c.path, strings.NewReader(c.body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			c.handler(w, r)
			if strings.Contains(w.Body.String(), "live_not_wired") || len(g.unhandled.Seen()) != 0 {
				t.Fatalf("got %d %s, unhandled %q; want an answer from here", w.Code, w.Body, g.unhandled.Seen())
			}
			switch name {
			case "auto":
				if g.model.called != 1 {
					t.Fatalf("model called %d times, want once", g.model.called)
				}
			case "check only":
				if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"enabled":true}` || g.model.called != 0 {
					t.Fatalf("got %d %s, model called %d", w.Code, w.Body, g.model.called)
				}
			case "publish":
				if g.gh.runs == 0 {
					t.Fatalf("the judged row was not published: %d %s", w.Code, w.Body)
				}
			}
		})
	}
}
