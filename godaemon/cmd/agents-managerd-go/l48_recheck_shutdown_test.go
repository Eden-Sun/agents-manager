package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func l48InTx(t *testing.T, w *l12World, table string, hook func()) {
	t.Helper()
	n := w.conn.Stats().MaxOpenConnections
	if n <= 0 {
		t.Fatal("the write pool has no limit")
	}
	w.conn.SetMaxIdleConns(n)
	ctx, cancel := context.WithTimeout(context.Background(), l6Deadline)
	defer cancel()
	for range n {
		conn, err := w.conn.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.Raw(func(dc any) error {
			r, ok := dc.(sqlite.HookRegisterer)
			if !ok {
				return errors.New("the connection takes no hooks")
			}
			r.RegisterPreUpdateHook(func(u sqlite.SQLitePreUpdateData) {
				if u.TableName == table {
					hook()
				}
			})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

const l48Queued = `INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, prompt_text, created_at) VALUES ('q','c','web','queued','pending','q','the next thing','2026-12-12T00:00:02.000Z');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('mq','c','q','user','the next thing','web','2026-12-12T00:00:02.000Z');
INSERT INTO bot_sleeps (bot_id, native_session_id, slept_at) VALUES ('b','sess','2026-12-12T00:00:00.000Z');`

func l48Live(t *testing.T, w *l12World) {
	t.Helper()
	w.clock.hurry()
	l12Transcript(t, w)
	w.core.hosts.sessions.LocalSession = hostwire.DefaultSession
	w.core.hosts.sessions.DefaultConnected.Store(true)
	w.lcRun.counts.Record("r", 0)
	idle := "idle"
	w.pane.SetPane(ports.HerdrPaneInfo{ID: "%1", AgentStatus: &idle})
	w.pane.SetAgent(ports.HerdrAgentInfo{Name: "%1", Kind: "claude", PaneID: "%1", Status: idle, TerminalID: l9Str("term"), AgentSession: &ports.HerdrAgentSession{Value: "sess"}})
	w.pane.SetSnapshot(json.RawMessage(`{"panes":[{"pane_id":"%1","agent":"claude"}],"workspaces":[]}`))
	w.pane.edit(func(p *l12Pane) { p.tail = l49Idle })
}

func l48Recheck(t *testing.T, w *l12World) (int, string) {
	t.Helper()
	deps.Configure(deps.Deps{DB: w.conn, DataDir: w.opts.dataDir, UIToken: auth.Fixed(l49Token), Upstream: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			_, _ = rw.Write([]byte(`{"ok":true}`))
			return
		}
		rw.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "core")
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/bots/b/recheck-status", strings.NewReader("{}"))
	r.Header.Set("X-AM-Token", l49Token)
	r.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(rec, r)
	return rec.Code, rec.Body.String()
}

func l48State(t *testing.T, w *l12World) []string {
	t.Helper()
	return l12Rows(t, w.core, "SELECT agent_status||' asleep='||(SELECT COUNT(*) FROM bot_sleeps) FROM runs WHERE id='r'")
}

func TestARecheckCutOffByAShutdownLeavesNothingHalfWrittenAndTheNextOneFinishes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	for name, tc := range map[string]struct {
		cut  func(t *testing.T, w *l12World, stop func())
		left string
	}{
		"after the screen was read": {func(_ *testing.T, w *l12World, stop func()) {
			w.pane.edit(func(p *l12Pane) { p.onAgent = stop })
		}, "working asleep=1"},
		"inside the transaction at its first write": {func(t *testing.T, w *l12World, stop func()) {
			l48InTx(t, w, "runs", stop)
		}, "working asleep=1"},
		"inside the transaction at its second write": {func(t *testing.T, w *l12World, stop func()) {
			l48InTx(t, w, "bot_sleeps", stop)
		}, "working asleep=1"},
		"after the commit and before the event": {func(_ *testing.T, w *l12World, stop func()) {
			tell := w.events.sink.BotStatus
			w.events.sink.BotStatus = func(ctx context.Context, bot ports.BotID) error {
				stop()
				return tell(ctx, bot)
			}
		}, "idle asleep=0"},
	} {
		t.Run(name, func(t *testing.T) {
			w := l12Core(t, l48Queued)
			l12Exec(t, w.core, "UPDATE runs SET agent_status='working', terminal_id='term' WHERE id='r'")
			l48Live(t, w)
			var cuts atomic.Int32
			tc.cut(t, w, func() {
				cuts.Add(1)
				w.state.Stop()
			})
			code, body := l48Recheck(t, w)
			if cuts.Load() == 0 {
				t.Fatalf("the shutdown never happened: %d %s", code, body)
			}
			l12Stop(t, w)
			l12Want(t, "state after the shutdown", l48State(t, w), tc.left)
			l12Want(t, "queue after the shutdown", l12Rows(t, w.core, "SELECT status FROM turns WHERE id='q'"), "queued")
			l12Want(t, "sent by the daemon that stopped", w.pane.got())

			next := l12Restart(t, w)
			l48Live(t, next)
			code, body = l48Recheck(t, next)
			if code != http.StatusOK || !strings.Contains(body, `"outcome":"idle"`) {
				t.Fatalf("recheck after the restart: %d %s", code, body)
			}
			l12Until(t, "the queued prompt is submitted", func() bool { return len(next.pane.got()) > 0 })
			l12Until(t, "the queued prompt is on its way", func() bool {
				return l12Rows(t, next.core, "SELECT status||' '||delivery FROM turns WHERE id='q'")[0] == "in_flight ok"
			})
			l12Stop(t, next)
			l12Want(t, "state", l48State(t, next), "idle asleep=0")
			l12Want(t, "sent", next.pane.got(), "the next thing")

			last := l12Restart(t, next)
			l48Live(t, last)
			if code, body := l48Recheck(t, last); code != http.StatusOK {
				t.Fatalf("recheck after the prompt was sent: %d %s", code, body)
			}
			l12Stop(t, last)
			l12Want(t, "sent again", last.pane.got())
			l12Want(t, "turns", l12Rows(t, last.core, "SELECT id||' '||status FROM turns"), "q in_flight")
		})
	}
}
