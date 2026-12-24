package core

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
)

type failingInbox struct{}

func (failingInbox) Accept(context.Context, hookrecv.HookBody, hookinbox.Source) (hookinbox.Accepted, error) {
	return hookinbox.Duplicate, errors.New("disk full")
}

func stopHook(bot, promptID string) string {
	return `{"bot_id":"` + bot + `","provider":"claude","payload":{"hook_event_name":"Stop","session_id":"s1","prompt_id":"` + promptID + `"},"received_at":"2026-09-17T12:00:00.000Z"}`
}

func (e *env) hook(provider, body, token string) (int, string) {
	headers := []string{}
	if token != "" {
		headers = []string{"X-AM-Bot-Token", token}
	}
	w := e.do(http.MethodPost, "/hook/"+provider, body, headers)
	return w.Code, strings.TrimSpace(w.Body.String())
}

func (e *env) inboxRows(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT COUNT(*) FROM hook_events")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTheHookEndpointDoesNotRevealWhetherABotIDExists(t *testing.T) {
	e := newEnv(t)
	var seen []string
	for _, c := range [][2]string{{"b", "wrong"}, {"gone", "wrong"}, {"gone", ""}, {"no-such-bot", "wrong"}} {
		code, body := e.hook("claude", stopHook(c[0], "p1"), c[1])
		seen = append(seen, http.StatusText(code)+body)
	}
	for _, s := range seen {
		if s != `Unauthorized{"error":"unknown bot or bad token"}` {
			t.Fatalf("%v", seen)
		}
	}
	if code, body := e.hook("claude", stopHook("gone", "p1"), "tok"); code != http.StatusGone || body != `{"error":"bot deleted"}` {
		t.Fatalf("%d %s", code, body)
	}
	if n := e.inboxRows(t); n != 0 {
		t.Fatalf("rows = %d", n)
	}
	e.calls(t, "")
}

func TestAPersistedHookIsInTheDatabaseBeforeThe200ComesBack(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		code, body := e.hook("claude", stopHook("b", "p1"), "tok")
		want := `{"stored":false}`
		if i == 0 {
			want = `{"stored":true}`
		}
		if code != http.StatusOK || body != want {
			t.Fatalf("send %d: %d %s", i, code, body)
		}
	}
	if n := e.inboxRows(t); n != 1 {
		t.Fatalf("rows = %d", n)
	}
	if code, _ := e.hook("CLAUDE", strings.Replace(stopHook("b", "p2"), `"provider":"claude",`, ``, 1), "tok"); code != http.StatusOK {
		t.Fatal(code)
	}
	if n := e.inboxRows(t); n != 2 {
		t.Fatalf("two different hooks: rows = %d", n)
	}
	e.calls(t, "wake,wake,wake,wake")
}

func TestAHookFromAnotherProviderIsA409NamingBoth(t *testing.T) {
	e := newEnv(t)
	code, body := e.hook("claude", strings.Replace(stopHook("cx", "p1"), `"provider":"claude"`, `"provider":"Claude"`, 1), "tok-cx")
	if code != http.StatusConflict || body != `{"bot_kind":"codex","error":"provider_mismatch","provider":"claude"}` {
		t.Fatalf("%d %s", code, body)
	}
	if n := e.inboxRows(t); n != 0 {
		t.Fatalf("rows = %d", n)
	}
}

func TestStatuslineStaysFireAndForget(t *testing.T) {
	e := newEnv(t)
	body := `{"bot_id":"b","provider":"claude","payload":{"hook_event_name":"StatusLine","status_line":"…"},"received_at":"2026-09-17T12:00:00.000Z"}`
	if code, out := e.hook("claude", body, "tok"); code != http.StatusOK || out != `{}` {
		t.Fatalf("%d %s", code, out)
	}
	if n := e.inboxRows(t); n != 0 {
		t.Fatalf("rows = %d", n)
	}
	e.calls(t, "statusline:b:claude")
}

func TestAHookThatCannotBePersistedIsNotAnsweredWith200(t *testing.T) {
	e := newEnv(t)
	rt := *runtime.Load()
	rt.Inbox = failingInbox{}
	if err := Configure(rt); err != nil {
		t.Fatal(err)
	}
	if code, body := e.hook("claude", stopHook("b", "p1"), "tok"); code != http.StatusServiceUnavailable || body != `{"error":"not persisted"}` {
		t.Fatalf("%d %s", code, body)
	}
	e.calls(t, "")
}

func TestAHookBodyGoCannotMirrorGoesToRustAndNeedsNoUIToken(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		body string
		code int
		want string
	}{
		{`{"provider":"claude"}`, http.StatusUnprocessableEntity, "Failed to deserialize the JSON body into the target type: missing field `bot_id` at line 1 column 21"},
		{`not json`, http.StatusBadRequest, "Failed to parse the request body as JSON: expected ident at line 1 column 2"},
		{`{"bot_id":1}`, http.StatusUnprocessableEntity, "Failed to deserialize the JSON body into the target type: bot_id: invalid type: integer `1`, expected a string at line 1 column 11"},
	}
	for _, c := range cases {
		code, body := e.hook("claude", c.body, "tok")
		if code != c.code || body != c.want {
			t.Fatalf("%s: %d %q, want %d %q", c.body, code, body, c.code, c.want)
		}
	}
	if len(e.up.Seen()) != 0 {
		t.Fatalf("hits %v, want none", e.up.Seen())
	}
}

func TestTheHookBotReadMatchesTheSchema(t *testing.T) {
	e := newEnv(t)
	if b, err := readHookBot(context.Background(), e.store, "gone"); err != nil || !b.Found || !b.Deleted || b.Kind != "claude" || b.Token != "tok" {
		t.Fatalf("%+v", b)
	}
}

func TestAHookWhoseBotCannotBeReadIsSpooledNotRefusedAsABadToken(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := e.req(http.MethodPost, "/hook/claude", stopHook("b", "p1"), []string{"X-AM-Bot-Token", "tok"}).WithContext(ctx)
	if w := e.serve(r); w.Code != http.StatusServiceUnavailable || strings.TrimSpace(w.Body.String()) != `{"error":"unavailable"}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
