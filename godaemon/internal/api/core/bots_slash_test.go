package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type slashFake struct {
	calls  []string
	out    prompt.LoginOut
	action lowpriority.Action
	run    string
	err    error
}

func (f *slashFake) Login(_ context.Context, bot string) (prompt.LoginOut, error) {
	f.calls = append(f.calls, "login:"+bot)
	return f.out, f.err
}

func (f *slashFake) Press(_ context.Context, bot db.Bot) (lowpriority.Action, string, error) {
	f.calls = append(f.calls, "press:"+bot.ID+":"+bot.Kind)
	return f.action, f.run, f.err
}

func withSlash(t *testing.T, e *env, login, low bool) *slashFake {
	t.Helper()
	rt := *runtime.Load()
	f := &slashFake{}
	if login {
		rt.Login = f
	}
	if low {
		rt.LowPrio = f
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
	f := withSlash(t, e, true, true)
	f.out = prompt.LoginOut{RunID: "r1", Kind: "grok", Command: "/login"}
	want(t, e.do(http.MethodPost, "/api/bots/b/login", "", asUser), http.StatusOK, `{"run_id":"r1","kind":"grok","command":"/login"}`)
	want(t, e.do(http.MethodPost, "/api/bots/agm/login", "{}", asAGM), http.StatusOK, `{"run_id":"r1","kind":"grok","command":"/login"}`)
	f.want(t, "login:b,login:agm")
}

func TestLowPriorityReadsTheBotThenAnswersStartOrStop(t *testing.T) {
	e := newEnv(t)
	f := withSlash(t, e, true, true)
	f.run = "r9"
	want(t, e.do(http.MethodPost, "/api/bots/b/low-priority", "", asUser), http.StatusOK, `{"action":"start","run_id":"r9"}`)
	f.action = lowpriority.Stop
	want(t, e.do(http.MethodPost, "/api/bots/cx/low-priority", "", asUser), http.StatusOK, `{"action":"stop","run_id":"r9"}`)
	want(t, e.do(http.MethodPost, "/api/bots/gone/low-priority", "", asUser), http.StatusOK, `{"action":"stop","run_id":"r9"}`)
	want(t, e.do(http.MethodPost, "/api/bots/nobody/low-priority", "", asUser), http.StatusNotFound, `{"error":"not_found","what":"bot"}`)
	want(t, e.do(http.MethodPost, "/api/bots/agm/low-priority", "", asAGM), http.StatusNotFound, `{"error":"not_found","what":"bot"}`)
	f.want(t, "press:b:claude,press:cx:codex,press:gone:claude")
}

func TestLoginAndLowPriorityKeepTheLifecycleRefusalShape(t *testing.T) {
	e := newEnv(t)
	f := withSlash(t, e, true, true)
	for _, c := range []struct {
		err  error
		code int
		body string
	}{
		{ports.NewLcConflict("agent_busy", map[string]any{"bot_id": "b", "run_id": "r"}), http.StatusConflict, `{"bot_id":"b","error":"conflict","reason":"agent_busy","run_id":"r"}`},
		{&ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "low_priority_unsupported", "kind": "codex", "message": "codex has no /low-priority command"}}, http.StatusBadRequest, `{"error":"low_priority_unsupported","kind":"codex","message":"codex has no /low-priority command"}`},
		{&ports.LcError{Kind: ports.LcUpstream, Message: "pane_typed_not_persisted: disk full"}, http.StatusBadGateway, `{"error":"upstream","message":"pane_typed_not_persisted: disk full"}`},
		{&ports.LcError{Kind: ports.LcNotFound, Message: "bot"}, http.StatusNotFound, `{"error":"not_found","what":"bot"}`},
	} {
		f.err = c.err
		want(t, e.do(http.MethodPost, "/api/bots/b/login", "", asUser), c.code, c.body)
		want(t, e.do(http.MethodPost, "/api/bots/b/low-priority", "", asUser), c.code, c.body)
	}
}

func TestLoginAndLowPriorityAreForTheUserAndAGMOnly(t *testing.T) {
	e := newEnv(t)
	f := withSlash(t, e, true, true)
	for _, p := range []string{"/api/bots/b/login", "/api/bots/b/low-priority", "/api/bots/plain/login", "/api/bots/plain/low-priority"} {
		if w := e.do(http.MethodPost, p, "", asPlain); w.Code != http.StatusForbidden {
			t.Fatalf("plain %s: %d %s", p, w.Code, w.Body)
		}
	}
	f.want(t, "")
}

func TestUnwiredLoginOrLowPriorityIsNotWiredAndNeverReachesRust(t *testing.T) {
	e := newEnv(t)
	withSlash(t, e, false, false)
	for _, c := range []struct{ path, what string }{{"/api/bots/b/login", "bot login"}, {"/api/bots/b/low-priority", "low priority"}} {
		w := e.do(http.MethodPost, c.path, "", asUser)
		want(t, w, http.StatusServiceUnavailable, `{"error":"unavailable","reason":"not_wired","retryable":false,"what":"`+c.what+`"}`)
		if w.Header().Get("Retry-After") == "" {
			t.Fatalf("%s: a 503 carries Retry-After", c.path)
		}
	}
	if len(e.up.Seen()) != 0 {
		t.Fatalf("an unwired route must not be proxied: %v", e.up.Seen())
	}
}

func TestAnUnconfiguredRuntimeAnswersNotWiredForLoginAndLowPriority(t *testing.T) {
	e := newEnv(t)
	reset()
	for _, p := range []string{"/api/bots/b/login", "/api/bots/b/low-priority"} {
		if w := e.do(http.MethodPost, p, "", asUser); w.Code != http.StatusServiceUnavailable || w.Body.String() != `{"error":"unavailable","reason":"live_not_wired"}` {
			t.Fatalf("%s: %d %s", p, w.Code, w.Body)
		}
	}
	if len(e.up.Seen()) != 0 {
		t.Fatalf("unhandled %v", e.up.Seen())
	}
}
