package panes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type livePanes struct{ calls []string }

func (p *livePanes) Focus(_ context.Context, paneID, host string) (map[string]any, error) {
	p.calls = append(p.calls, "focus "+host+" "+paneID)
	return map[string]any{"focused": true, "pane_id": paneID}, nil
}

func (p *livePanes) Adopt(context.Context, string, string, reconcile.AdoptIn) (map[string]any, error) {
	return nil, nil
}

func (p *livePanes) CloseTracked(_ context.Context, host, paneID string, confirmed bool) (map[string]any, error) {
	if confirmed {
		p.calls = append(p.calls, "close "+host+" "+paneID+" confirmed")
	}
	return map[string]any{}, nil
}

func (p *livePanes) SetAlias(context.Context, string, string, string) (map[string]any, error) {
	return nil, nil
}

func TestPaneRoutesReadQueriesLikeAxumInsteadOfAnsweringNotFound(t *testing.T) {
	_, ro := testdb.Fresh(t, "")
	unhandled := depstest.Live(t, deps.Deps{DB: ro, UIToken: auth.Fixed("ui")})
	fake := &livePanes{}
	if err := Configure(Runtime{Panes: fake, Authority: &Authority{}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Reset)
	for target, want := range map[string]string{
		"/api/panes/w1/focus?host=far&host=box&x=%zz":   `"pane_id":"w1"`,
		"/api/panes/w2/close?confirm=0&confirm=1&y=%ff": `{}`,
		"/api/panes/%ff/focus":                          "Invalid UTF-8 in `id`",
	} {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+target, nil)
		r.Header.Set("X-AM-Token", "ui")
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
		if w.Code == http.StatusNotFound || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: got %d %s, want a Go answer containing %s", target, w.Code, w.Body.String(), want)
		}
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Errorf("requests that reached no Go handler: %v", seen)
	}
	slices.Sort(fake.calls)
	if strings.Join(fake.calls, "|") != "close local w2 confirmed|focus box w1" {
		t.Errorf("calls = %q", fake.calls)
	}
}
