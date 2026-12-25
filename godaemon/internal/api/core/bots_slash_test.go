package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type slashFake struct {
	calls []string
	out   prompt.LoginOut
	err   error
}

func (f *slashFake) Login(_ context.Context, bot string) (prompt.LoginOut, error) {
	f.calls = append(f.calls, "login:"+bot)
	return f.out, f.err
}

func withSlash(t *testing.T, e *env, login bool) *slashFake {
	t.Helper()
	rt := *runtime.Load()
	f := &slashFake{}
	if login {
		rt.Login = f
	}
	if err := Configure(rt); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *slashFake) want(t *testing.T, calls string) {
	t.Helper()
	if got := strings.Join(f.calls, ","); got != calls {
		t.Fatalf("calls = %q, want %q", got, calls)
	}
}

func TestLoginAnswersTheLifecycleOutcomeLikeRust(t *testing.T) {
	e := newEnv(t)
	f := withSlash(t, e, true)
	f.out = prompt.LoginOut{RunID: "r1", Kind: "grok", Command: "/login"}
	want(t, e.do(http.MethodPost, "/api/bots/b/login", "", asUser), http.StatusOK, `{"run_id":"r1","kind":"grok","command":"/login"}`)
	want(t, e.do(http.MethodPost, "/api/bots/agm/login", "{}", asAGM), http.StatusOK, `{"run_id":"r1","kind":"grok","command":"/login"}`)
	f.want(t, "login:b,login:agm")
}

func TestLoginKeepTheLifecycleRefusalShape(t *testing.T) {
	e := newEnv(t)
	f := withSlash(t, e, true)
	for _, c := range []struct {
		err  error
		code int
		body string
	}{
		{ports.NewLcConflict("agent_busy", map[string]any{"bot_id": "b", "run_id": "r"}), http.StatusConflict, `{"bot_id":"b","error":"conflict","reason":"agent_busy","run_id":"r"}`},
		{&ports.LcError{Kind: ports.LcUpstream, Message: "pane_typed_not_persisted: disk full"}, http.StatusBadGateway, `{"error":"upstream","message":"pane_typed_not_persisted: disk full"}`},
		{&ports.LcError{Kind: ports.LcNotFound, Message: "bot"}, http.StatusNotFound, `{"error":"not_found","what":"bot"}`},
	} {
		f.err = c.err
		want(t, e.do(http.MethodPost, "/api/bots/b/login", "", asUser), c.code, c.body)
	}
}

func TestLoginAreForTheUserAndAGMOnly(t *testing.T) {
	e := newEnv(t)
	f := withSlash(t, e, true)
	for _, p := range []string{"/api/bots/b/login", "/api/bots/plain/login"} {
		if w := e.do(http.MethodPost, p, "", asPlain); w.Code != http.StatusForbidden {
			t.Fatalf("plain %s: %d %s", p, w.Code, w.Body)
		}
	}
	f.want(t, "")
}

func TestUnwiredLoginIsNotWiredAndNeverReachesRust(t *testing.T) {
	e := newEnv(t)
	withSlash(t, e, false)
	w := e.do(http.MethodPost, "/api/bots/b/login", "", asUser)
	want(t, w, http.StatusServiceUnavailable, `{"error":"unavailable","reason":"not_wired","retryable":false,"what":"bot login"}`)
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("a 503 carries Retry-After")
	}
	if len(e.up.Seen()) != 0 {
		t.Fatalf("an unwired route must not be proxied: %v", e.up.Seen())
	}
}

func TestAnUnconfiguredRuntimeAnswersNotWiredForLogin(t *testing.T) {
	e := newEnv(t)
	reset()
	if w := e.do(http.MethodPost, "/api/bots/b/login", "", asUser); w.Code != http.StatusServiceUnavailable || w.Body.String() != `{"error":"unavailable","reason":"live_not_wired"}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(e.up.Seen()) != 0 {
		t.Fatalf("unhandled %v", e.up.Seen())
	}
}
