package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

type m20DenyGate struct{}

func (m20DenyGate) Enter(context.Context) (func(), bool) { return nil, false }

func m20WSRig(t *testing.T, gate deps.Gate) (*core, string, *[]string) {
	t.Helper()
	var seen []string
	deps.Configure(deps.Deps{
		UIToken: auth.Fixed(wsTestToken),
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, r.Method+" "+r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}),
		Gate: gate,
	})
	t.Cleanup(deps.Reset)
	t.Cleanup(func() { liveWS.Store(nil) })
	t.Cleanup(func() { deps.SetEmitter(nil) })
	c := shadowCore(t, nil)
	srv := httptest.NewServer(routes.Handler(http.NotFoundHandler()))
	t.Cleanup(srv.Close)
	return c, srv.URL, &seen
}

func TestWSFollowsTheReadRoutesListAndTheDatabaseGate(t *testing.T) {
	dial := func(t *testing.T, url string) int {
		t.Helper()
		conn, resp, err := websocket.Dial(testCtx(t), url+"/ws?since=0&token="+wsTestToken, nil)
		if err != nil {
			if resp == nil {
				t.Fatal(err)
			}
			return resp.StatusCode
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		return http.StatusSwitchingProtocols
	}

	c, url, seen := m20WSRig(t, nil)
	c.publishWS()
	t.Setenv(deps.ReadRoutesEnv, "/ws")
	*seen = nil
	if code := dial(t, url); code != http.StatusSwitchingProtocols || len(*seen) != 0 {
		t.Fatalf("listed /ws with its group off = %d %v, want Go", code, *seen)
	}

	t.Setenv(deps.P2GroupsEnv, wsGroup)
	t.Setenv(deps.ReadRoutesEnv, "")
	*seen = nil
	if code := dial(t, url); code != http.StatusTeapot || !reflect.DeepEqual(*seen, []string{"GET /ws"}) {
		t.Fatalf("unlisted /ws with its group on = %d %v, want Rust", code, *seen)
	}

	c2, url2, seen2 := m20WSRig(t, m20DenyGate{})
	c2.publishWS()
	t.Setenv(deps.ReadRoutesEnv, "/ws")
	*seen2 = nil
	if code := dial(t, url2); code != http.StatusTeapot || !reflect.DeepEqual(*seen2, []string{"GET /ws"}) {
		t.Fatalf("listed /ws behind a closed gate = %d %v, want Rust", code, *seen2)
	}
}
