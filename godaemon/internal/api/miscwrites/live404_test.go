package miscwrites

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type livePanes struct{ reads []string }

func (p *livePanes) ReadPane(_ context.Context, host, paneID, socket string, lines uint32) (PaneText, error) {
	p.reads = append(p.reads, host+" "+paneID+" "+socket)
	return PaneText{HerdrPaneRead: ports.HerdrPaneRead{Text: "hi", Source: "visible"}}, nil
}

type livePush struct {
	Push
	removed []string
}

func (p *livePush) Unsubscribe(_ context.Context, _ auth.Principal, endpoint string) (map[string]any, error) {
	p.removed = append(p.removed, endpoint)
	return map[string]any{"ok": true, "removed": 0}, nil
}

func liveSend(t *testing.T, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1"+target, nil)
	r.Header.Set("X-AM-Token", gateUIToken)
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func TestLiveMiscWritesReadQueriesLikeAxumInsteadOfAnsweringNotFound(t *testing.T) {
	_, ro := testdb.Fresh(t, "")
	t.Setenv(deps.P2GroupsEnv, group)
	deps.Configure(deps.Deps{DB: ro, UIToken: auth.Fixed(gateUIToken), Standalone: true, Live: true, Upstream: http.NotFoundHandler()})
	t.Cleanup(deps.Reset)
	panes, push := &livePanes{}, &livePush{}
	Configure(Runtime{Push: push, Mem: &Mem{Known: func(_ context.Context, host string) bool { return host == "local" }, Panes: panes}})
	t.Cleanup(Reset)
	for _, tc := range []struct {
		method, target string
		status         int
		has            string
	}{
		{http.MethodGet, "/api/mem/processes/pane?host=far&host=local&pane_id=w1&socket=%zz", http.StatusOK, `"pane_id":"w1"`},
		{http.MethodGet, "/api/mem/processes/pane?pane_id=w0&pane_id=w2&x=%ff", http.StatusOK, `"pane_id":"w2"`},
		{http.MethodDelete, "/api/push/subscriptions?endpoint=https%3A%2F%2Fe%2F1&x=1&x=2", http.StatusOK, `"ok":true`},
		{http.MethodDelete, "/api/push/subscriptions?endpoint=a&endpoint=b", http.StatusBadRequest, "duplicate field `endpoint`"},
		{http.MethodDelete, "/api/push/subscriptions?x=%zz", http.StatusBadRequest, "missing field `endpoint`"},
	} {
		w := liveSend(t, tc.method, tc.target)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.has) {
			t.Errorf("%s %s: got %d %s, want %d containing %s", tc.method, tc.target, w.Code, w.Body.String(), tc.status, tc.has)
		}
	}
	if strings.Join(panes.reads, "|") != "local w1 %zz|local w2 " {
		t.Errorf("pane reads = %q", panes.reads)
	}
	if strings.Join(push.removed, "|") != "https://e/1" {
		t.Errorf("unsubscribed = %q", push.removed)
	}
}

func TestCollisionCheckTakesAnIssueNumberBeyondInt64LikeRust(t *testing.T) {
	store, _ := testdb.ShadowStore(t, collisionSeed)
	var got []judge.ClaimAsk
	rt := &Runtime{Collision: &Collision{Store: store, Schedule: func(_ context.Context, ask judge.ClaimAsk) { got = append(got, ask) }}}
	body := `{"issue":18446744073709551615,"title":"t","child":"c"}`
	resp, err := postCollisionCheck(rt, collisionRequest(t, body, map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": "tok-b1"}))
	if err != nil || resp.status != http.StatusAccepted {
		t.Fatalf("got %+v %v, want 202", resp, err)
	}
	if len(got) != 1 || got[0].Issue == nil || *got[0].Issue != math.MaxUint64 {
		t.Fatalf("queued ask: %+v", got)
	}
}
