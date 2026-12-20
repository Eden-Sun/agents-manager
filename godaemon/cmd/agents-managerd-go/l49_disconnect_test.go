package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const (
	l49Token = "ui-l49-token"
	l49Idle  = "✻ Worked for 5s · done 1:07 AM"
)

type l49Op struct {
	path  string
	body  string
	prep  func(t *testing.T, w *l12World)
	mid   string
	sent  []string
	keys  []string
	turns []string
	said  []string
}

func l49Draft(text string) func(*testing.T, *l12World) {
	return func(_ *testing.T, w *l12World) { w.pane.edit(func(p *l12Pane) { p.composer = text }) }
}

var l49Ops = map[string]l49Op{
	"prompt": {path: "prompt", body: `{"text":"hello there","client_request_id":"c1"}`, mid: "typed",
		sent: []string{"hello there"}, keys: []string{"enter"}, turns: []string{"c1 web in_flight ok"}, said: []string{"hello there web"}},
	"suggestion": {path: "suggestion/accept", body: `{"suggestion":"run the tests","client_request_id":"c1"}`, mid: "tab",
		prep: func(_ *testing.T, w *l12World) { w.pane.edit(func(p *l12Pane) { p.hint = "run the tests" }) },
		sent: []string{"run the tests"}, keys: []string{"tab", "enter"}, turns: []string{"c1 web in_flight ok"}, said: []string{"run the tests web"}},
	"draft": {path: "prompt", body: `{"submit_draft":true,"client_request_id":"c1","expect_draft_token":"` + composerdraft.DraftToken("r", "%1", "half a thought") + `"}`, mid: "enter",
		prep: l49Draft("half a thought"),
		sent: []string{"half a thought"}, keys: []string{"enter"}, turns: []string{"c1 web in_flight ok"}, said: []string{"half a thought web"}},
	"text": {path: "text", body: `{"text":"one more thing","record":true}`, mid: "typed",
		prep: func(t *testing.T, w *l12World) { l12Exec(t, w.core, l6Turn) },
		sent: []string{"one more thing"}, keys: []string{"enter"}, turns: []string{"- web in_flight ok"}, said: []string{"do it web", "one more thing web"}},
	"keys":         {path: "keys", body: `{"keys":["esc"]}`, mid: "esc", keys: []string{"esc"}},
	"compact":      {path: "compact", mid: "typed", sent: []string{"/compact"}, keys: []string{"enter"}},
	"login":        {path: "login", mid: "typed", sent: []string{"/login"}, keys: []string{"enter"}},
	"low-priority": {path: "low-priority", mid: "typed", sent: []string{"/low-priority"}, keys: []string{"enter"}},
	"codex compact": {path: "compact", mid: "typed",
		prep: func(t *testing.T, w *l12World) { l12Exec(t, w.core, "UPDATE bots SET kind='codex' WHERE id='b'") },
		sent: []string{"/compact"}, keys: []string{"enter"}, turns: []string{"- external in_flight ok"}},
}

func l49World(t *testing.T, op l49Op) (*l12World, func(ctx context.Context) int) {
	t.Helper()
	w := l12Core(t, "")
	w.clock.hurry()
	l12Transcript(t, w)
	l12Exec(t, w.core, "UPDATE runs SET pane_typed=0 WHERE id='r'")
	w.pane.edit(func(p *l12Pane) { p.tail = l49Idle })
	if op.prep != nil {
		op.prep(t, w)
	}
	lowpriority.MarkStopped("b")
	deps.Configure(deps.Deps{DB: w.conn, DataDir: w.opts.dataDir, UIToken: auth.Fixed(l49Token), Upstream: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			_, _ = rw.Write([]byte(`{"ok":true}`))
			return
		}
		rw.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "core")
	handler := routes.Handler(http.NotFoundHandler())
	return w, func(ctx context.Context) int {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/api/bots/b/"+op.path, strings.NewReader(op.body))
		r.Header.Set("X-AM-Token", l49Token)
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Logf("%s: %d %s", op.path, rec.Code, rec.Body.String())
		}
		return rec.Code
	}
}

func l49Records(t *testing.T, w *l12World) (turns, said, typed []string) {
	t.Helper()
	return l12Rows(t, w.core, "SELECT COALESCE(client_request_id,'-')||' '||origin||' '||status||' '||delivery FROM turns ORDER BY rowid"),
		l12Rows(t, w.core, "SELECT content||' '||source FROM messages ORDER BY rowid"),
		l12Rows(t, w.core, "SELECT pane_typed FROM runs WHERE id='r'")
}

func l49Pressed(w *l12World) (sent, keyed, typed []string) {
	w.pane.edit(func(p *l12Pane) {
		sent, keyed, typed = slices.Clone(p.sent), slices.Clone(p.keyed), slices.Clone(p.typed)
	})
	return sent, keyed, typed
}

func l49Free(t *testing.T, w *l12World) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), l6Deadline)
	defer cancel()
	guard, err := w.state.BotLocks.LockBot(ctx, "b")
	if err != nil {
		t.Fatalf("the bot lock was not given back: %v", err)
	}
	guard.Unlock()
}

func l49Untouched(t *testing.T, w *l12World, act func()) {
	t.Helper()
	turns, said, mark := l49Records(t, w)
	act()
	sent, keyed, typed := l49Pressed(w)
	if len(sent)+len(keyed)+len(typed) != 0 {
		t.Fatalf("the pane was touched: sent %q, keys %q, typed %q", sent, keyed, typed)
	}
	turnsNow, saidNow, markNow := l49Records(t, w)
	l12Want(t, "turns", turnsNow, turns...)
	l12Want(t, "messages", saidNow, said...)
	l12Want(t, "pane_typed", markNow, mark...)
}

func l49GoneWhileWaiting(t *testing.T, w *l12World, post func(context.Context) int) {
	t.Helper()
	guard, err := w.state.BotLocks.LockBot(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	asked, _ := w.locks.counts()
	ctx, cancel := context.WithCancel(context.Background())
	code := make(chan int, 1)
	go func() { code <- post(ctx) }()
	l12Until(t, "the request waits for the bot lock", func() bool { n, _ := w.locks.counts(); return n > asked })
	cancel()
	select {
	case got := <-code:
		if got == http.StatusOK {
			t.Fatal("a request that never got the lock reported success")
		}
	case <-time.After(l6Deadline):
		t.Fatal("the request still waits for the lock after its caller left")
	}
	guard.Unlock()
}

func TestACallerGoneBeforeTheLockIsTakenLeavesThePaneAndTheRecordsAlone(t *testing.T) {
	for name, op := range l49Ops {
		t.Run(name, func(t *testing.T) {
			w, post := l49World(t, op)
			l49Untouched(t, w, func() { l49GoneWhileWaiting(t, w, post) })
			l49Free(t, w)
		})
	}
}

func TestACallerGoneAsTheLockIsTakenLeavesThePaneAndTheRecordsAlone(t *testing.T) {
	for name, op := range l49Ops {
		t.Run(name, func(t *testing.T) {
			w, post := l49World(t, op)
			l49Untouched(t, w, func() {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				w.locks.mu.Lock()
				w.locks.onLocked = cancel
				w.locks.mu.Unlock()
				if got := post(ctx); got == http.StatusOK {
					t.Fatal("a request whose caller was gone reported success")
				}
				if ctx.Err() == nil {
					t.Fatal("the request never took the bot lock")
				}
				w.locks.mu.Lock()
				w.locks.onLocked = nil
				w.locks.mu.Unlock()
			})
			l49Free(t, w)
		})
	}
}

func l49Finishes(t *testing.T, w *l12World, op l49Op, post func(context.Context) int, arm func(p *l12Pane, cancel func())) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.pane.edit(func(p *l12Pane) { arm(p, cancel) })
	if got := post(ctx); got != http.StatusOK {
		t.Fatalf("status = %d", got)
	}
	if ctx.Err() == nil {
		t.Fatal("the caller never left")
	}
	sent, keyed, _ := l49Pressed(w)
	l12Want(t, "sent", sent, op.sent...)
	l12Want(t, "keys", keyed, op.keys...)
	turns, said, mark := l49Records(t, w)
	l12Want(t, "turns", turns, op.turns...)
	l12Want(t, "messages", said, op.said...)
	if op.path != "keys" {
		l12Want(t, "pane_typed", mark, "1")
	}
	l49Free(t, w)
}

func TestACallerGoneBetweenTheTextAndTheEnterStillGetsItSentAndRecordedOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	for name, op := range l49Ops {
		t.Run(name, func(t *testing.T) {
			w, post := l49World(t, op)
			l49Finishes(t, w, op, post, func(p *l12Pane, cancel func()) {
				if op.mid == "typed" {
					p.onTyped = cancel
					return
				}
				p.onKeys = func(before bool, keys []string) {
					if before == (op.mid != "tab") && strings.EqualFold(keys[0], op.mid) {
						cancel()
					}
				}
			})
		})
	}
}

func TestACallerGoneAfterTheEnterStillGetsItRecordedOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	for name, op := range l49Ops {
		t.Run(name, func(t *testing.T) {
			w, post := l49World(t, op)
			last := op.keys[len(op.keys)-1]
			l49Finishes(t, w, op, post, func(p *l12Pane, cancel func()) {
				p.onKeys = func(before bool, keys []string) {
					if !before && strings.EqualFold(keys[0], last) {
						cancel()
					}
				}
			})
		})
	}
}

func TestPressingLowPriorityAgainAfterLeavingTheQueueForTheLockTogglesItOnce(t *testing.T) {
	op := l49Ops["low-priority"]
	w, post := l49World(t, op)
	l49GoneWhileWaiting(t, w, post)
	if got := post(context.Background()); got != http.StatusOK {
		t.Fatalf("status = %d", got)
	}
	l12Want(t, "sent", w.pane.got(), "/low-priority")
	if state := lowpriority.StateOf("b"); lowpriority.ActionFor(state, w.clock.Now().UTC().Format("2006-01-02T15:04:05.000Z")) != lowpriority.Stop {
		t.Fatalf("low priority is not recorded as on: %+v", state)
	}
	l49Free(t, w)
}
