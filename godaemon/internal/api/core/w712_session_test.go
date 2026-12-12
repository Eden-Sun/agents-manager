package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

type w712ChildAuth struct{}

func (w712ChildAuth) ChildAuthWired() bool { return true }

func (w712ChildAuth) AuthenticateChild(context.Context, string, string) (string, string, int) {
	return "", "", http.StatusUnauthorized
}

func TestSessionBootstrapRejectsEachMachineHeaderAndUntrustedCaller(t *testing.T) {
	e, up := routedEnv(t)
	e.rt.Port = 7791
	deps.SetChildAuthenticator(w712ChildAuth{})
	root := routes.Handler(http.NotFoundHandler())
	options := access.Options{ExternalState: func() access.State { return access.Disabled }, GatewaySecret: "test-gateway"}
	guarded := access.Guard(options)(root)
	call := func(h http.Handler, peer string, headers http.Header) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/session", nil)
		r.RemoteAddr = peer
		if headers != nil {
			r.Header = headers.Clone()
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	want(t, call(guarded, "127.0.0.1:32123", nil), http.StatusOK, `{"port":7791,"token":"ui-core-token"}`)
	loop := "127.0.0.1:32123"
	remote := "192.0.2.42:32123"
	gateway := func(secret, addr string) http.Header {
		h := http.Header{}
		h.Set(access.GatewaySecretHeader, secret)
		h.Set(access.ClientAddrHeader, addr)
		return h
	}
	for _, header := range []string{"X-AM-Bot-Id", "X-AM-Bot-Token", "X-AM-Service-Id", "X-AM-Service-Token", "X-AM-Child-Spawn-Id", "X-AM-Child-Token"} {
		t.Run(header, func(t *testing.T) {
			h := http.Header{}
			h.Set(header, "fake-proof")
			want(t, call(guarded, loop, h), http.StatusForbidden, `{"error":"forbidden","reason":"user_only"}`)
		})
	}
	for _, tc := range []struct {
		name, peer string
		handler    http.Handler
		headers    http.Header
	}{
		{"no_guard", loop, root, nil},
		{"remote", remote, guarded, nil},
		{"forged_gateway", remote, guarded, gateway("wrong-proof", loop)},
		{"proxied_remote", loop, guarded, gateway("test-gateway", remote)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := call(tc.handler, tc.peer, tc.headers)
			if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), coreUIToken) {
				t.Fatalf("untrusted caller: %d %s", w.Code, w.Body)
			}
		})
	}
	if up.hits != 0 {
		t.Fatalf("%d upstream requests", up.hits)
	}
}

func TestSessionBootstrapRefusesMissingTokenOrPort(t *testing.T) {
	e, up := routedEnv(t)
	h := access.Guard(access.Options{ExternalState: func() access.State { return access.Disabled }})(routes.Handler(http.NotFoundHandler()))
	call := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "http://localhost/api/session", nil)
		r.RemoteAddr = "127.0.0.1:32123"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	want(t, call(), http.StatusServiceUnavailable, notWiredBody("port"))
	e.rt.Port = 7791
	deps.Configure(deps.Deps{DB: e.conn, UIToken: auth.Fixed(""), Upstream: up})
	want(t, call(), http.StatusServiceUnavailable, notWiredBody("ui_token"))
	if up.hits != 0 {
		t.Fatalf("%d upstream requests", up.hits)
	}
}

func TestHealthzAnswersAndBoundsAnExhaustedPoolToTwoSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, up := routedEnv(t)
		h := routes.Handler(http.NotFoundHandler())
		probe := func() *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/healthz", nil))
			return w
		}
		healthy := probe()
		var success struct {
			OK bool    `json:"ok"`
			MS *uint64 `json:"db_ms"`
		}
		if err := json.Unmarshal(healthy.Body.Bytes(), &success); healthy.Code != http.StatusOK || err != nil || !success.OK || success.MS == nil {
			t.Fatalf("healthy pool: %d %s (%v)", healthy.Code, healthy.Body, err)
		}
		e.conn.SetMaxOpenConns(1)
		held, err := e.conn.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		before := time.Now()
		want(t, probe(), http.StatusServiceUnavailable, `{"detail":"no DB connection within 2000ms","error":"db_unavailable","ok":false}`)
		if elapsed := time.Since(before); elapsed > 2*time.Second || elapsed <= 0 || up.hits != 0 {
			t.Fatalf("pool exhaustion returned after %s, forwarded %d", elapsed, up.hits)
		}
	})
}
