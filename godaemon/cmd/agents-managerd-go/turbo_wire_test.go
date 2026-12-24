package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
)

const turboRule = "────────────────────────────────────────────────────────────"

type turboHerdr struct {
	*portstest.FakeHerdrPort
	mu     sync.Mutex
	starts [][]string
	box    string
}

func (h *turboHerdr) AgentStart(ctx context.Context, fence ports.HostFence, session ports.SessionID, name, kind, pane string, args []string, timeout uint64) (ports.HerdrAgentInfo, error) {
	h.mu.Lock()
	h.starts = append(h.starts, slices.Clone(args))
	h.mu.Unlock()
	sessKind := "id"
	h.SetAgent(ports.HerdrAgentInfo{Name: pane, Kind: kind, PaneID: pane, Status: "idle", AgentSession: &ports.HerdrAgentSession{Kind: &sessKind, Value: "sess-turbo"}})
	return h.FakeHerdrPort.AgentStart(ctx, fence, session, name, kind, pane, args, timeout)
}

func (h *turboHerdr) PaneReadANSI(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, source ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return ports.HerdrPaneRead{PaneID: pane, Source: string(source), Format: "ansi", Text: turboRule + "\n" + h.box + "\n" + turboRule + "\n"}, nil
}

func (h *turboHerdr) started() [][]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.starts)
}

type turboQuiet struct{ turbo.Applier }

func (turboQuiet) Changed() {}

func turboCore(t *testing.T) (*w72Env, *turboHerdr) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("kind preflight on Windows uses winenv.Find")
	}
	fake := portstest.NewFakeHerdrPort(portstest.NewCallLog())
	h := &turboHerdr{FakeHerdrPort: fake, box: "❯"}
	host := portstest.NewFakeHostRuntime(portstest.NewCallLog())
	saved := domains
	defer func() { domains = saved }()
	at := slices.IndexFunc(saved, func(d domain) bool { return d.name == "hosts" })
	before := domain{"turbo ports", func(c *core) error {
		c.rt.HerdrPort = h
		return nil
	}}
	after := domain{"turbo hosts", func(c *core) error {
		c.rt.HostRuntime = host
		return nil
	}}
	domains = slices.Insert(slices.Insert(slices.Clone(saved), at+1, after), at, before)
	base := &bp1Env{t: t, c: shadowCore(t, nil)}
	e := &w72Env{bp1Env: base, herdr: fake}
	apibotExec(t, e.c, bp1Seed)
	depstest.Live(t, deps.Deps{DB: e.c.conn, UIToken: auth.Fixed(bp1UIToken)})
	t.Cleanup(deps.Reset)
	e.handler = routes.Handler(http.NotFoundHandler())

	fence, err := e.c.hosts.auth.CurrentFence(t.Context(), "local")
	if err != nil || fence == nil {
		t.Fatal("the local host has no fence", err)
	}
	session := e.c.hosts.sessions.LocalSession
	host.SetFence("local", *fence)
	host.SetBotSession("local", "w72-b", session)
	host.SetConnected(*fence, session, true)
	apibotExec(t, e.c, fmt.Sprintf(w72Seed, "claude"))
	apibotExec(t, e.c, "DELETE FROM messages; DELETE FROM turns")
	apibotExec(t, e.c, "UPDATE bots SET model='opus', effort='high' WHERE id='w72-b'")
	apibotExec(t, e.c, "UPDATE runs SET herdr_session='"+string(session)+"', native_session_id='sess-turbo' WHERE id='w72-run'")
	fake.SetAgent(ports.HerdrAgentInfo{Name: "w72-agent", Kind: "claude", PaneID: "w72-pane", Status: "idle"})
	return e, h
}

func turboRow(t *testing.T, e *w72Env) (db.Bot, db.Run) {
	t.Helper()
	var bot *db.Bot
	var run *db.Run
	if err := e.c.store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](t.Context(), q, "w72-b"); err != nil {
			return err
		}
		run, err = db.ActiveRun(t.Context(), q, "w72-b")
		return err
	}); err != nil || bot == nil || run == nil {
		t.Fatal(bot, run, err)
	}
	return *bot, *run
}

func TestTheComposerCheckPassesAnEmptyBoxAndADimSuggestionOnly(t *testing.T) {
	e, h := turboCore(t)
	bot, run := turboRow(t, e)
	for _, c := range []struct{ name, box, held string }{
		{"empty", "❯", ""},
		{"dim suggestion", "❯ \x1b[2mTry \"fix lint errors\"\x1b[0m", ""},
		{"real draft", "❯ fix the bug first", "composer_draft"},
	} {
		h.mu.Lock()
		h.box = c.box
		h.mu.Unlock()
		if got := e.c.turboComposerHeld(t.Context(), run, bot); got != c.held {
			t.Errorf("%s: %q, want %q", c.name, got, c.held)
		}
	}
}

func TestTurboRestartsAnIdleBotOntoFableAndBack(t *testing.T) {
	e, h := turboCore(t)
	rt := *e.c.hosts.cclass
	rt.Turbo = turboQuiet{e.c.turbo}
	cclass.Configure(rt)

	e.c.turbo.Pass(t.Context())
	time.Sleep(200 * time.Millisecond)
	if len(h.started()) != 0 || len(e.typed()) != 0 {
		t.Fatalf("the mode is off at start: %v %v", h.started(), e.typed())
	}

	set := func(on string) {
		t.Helper()
		if w := e.send(http.MethodPut, "/api/settings/turbo", `{"enabled":`+on+`}`); w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body)
		}
	}
	restart := func(n int) []string {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			e.c.turbo.Pass(t.Context())
			var state sql.NullString
			if err := e.c.conn.QueryRow("SELECT state FROM runs WHERE bot_id='w72-b' AND id<>'w72-run' ORDER BY rowid DESC LIMIT 1").Scan(&state); err != nil && err != sql.ErrNoRows {
				t.Fatal(err)
			}
			if starts := h.started(); len(starts) == n && state.String == "running" {
				return starts[n-1]
			}
			if time.Now().After(deadline) {
				t.Fatalf("no restart %d: starts=%v state=%q calls=%v", n, h.started(), state.String, e.typed())
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	follow := func(args []string, model string) {
		t.Helper()
		joined := " " + strings.Join(args, " ") + " "
		for _, want := range []string{" --model " + model + " ", " --effort high ", " --resume sess-turbo "} {
			if !strings.Contains(joined, want) {
				t.Fatalf("args %q lack %q", joined, want)
			}
		}
		apibotExec(t, e.c, "UPDATE runs SET agent_status='idle', native_session_id='sess-turbo' WHERE state='running'")
	}

	set("true")
	follow(restart(1), "fable")
	for range 3 {
		e.c.turbo.Pass(t.Context())
	}
	time.Sleep(300 * time.Millisecond)
	if n := len(h.started()); n != 1 {
		t.Fatalf("restarted %d times", n)
	}
	bot, run := turboRow(t, e)
	if _, state := e.c.turboView(t.Context(), bot, &run); state != "switched" {
		t.Fatal(state)
	}

	set("false")
	follow(restart(2), "opus")
	bot, _ = turboRow(t, e)
	if bot.Model == nil || *bot.Model != "opus" || bot.Effort == nil || *bot.Effort != "high" {
		t.Fatalf("the saved settings changed: %+v", bot)
	}
}
