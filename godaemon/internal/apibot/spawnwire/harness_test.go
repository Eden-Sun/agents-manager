package spawnwire

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	_ "modernc.org/sqlite"
)

const (
	waitLimit = 10 * time.Second
	seedSQL   = `
INSERT INTO projects(id,path,label,created_at) VALUES('p','/test','p','2026-01-01T00:00:00.000Z');
`
	textReply = `{"id":"fake-text","model":"claude-opus-5-5","content":[{"type":"text","text":"fixture"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"speed":"standard"}}`
	toolReply = `{"id":"fake-tool","model":"claude-opus-5-5","content":[{"type":"tool_use","id":"toolu_fixture","name":"bash","input":{"command":"true"}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"speed":"standard"}}`
)

type events struct{ turns atomic.Int32 }

func (*events) EmitMessageAdded(context.Context, string, db.Message) {}
func (e *events) EmitTurn(context.Context, string)                   { e.turns.Add(1) }
func (*events) BotStatusChanged(context.Context, string) error       { return nil }

type window struct{ held atomic.Bool }

func (*window) PortMode() ports.Mode { return ports.ModeReplay }

func (w *window) WindowHeld(context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	if w.held.Load() {
		return &ports.WindowHeld{}, nil, nil
	}
	return nil, nil, nil
}

type noAttachments struct{}

func (noAttachments) Resolve(context.Context, string, []string) ([]runtime.PromptAttachment, error) {
	return nil, nil
}
func (noAttachments) BindTx(context.Context, db.CoreConn, string, []string) error { return nil }

type countingTools struct{ calls atomic.Int32 }

func (c *countingTools) Execute(context.Context, core.ToolCall) (string, bool) {
	c.calls.Add(1)
	return "ok", true
}

type noStopper struct{}

func (noStopper) StopBotLocked(context.Context, ports.BotLockGuard) (bool, error) { return true, nil }

type noPreflight struct{}

func (noPreflight) HostConnected(context.Context, string) bool { return true }
func (noPreflight) Limits(context.Context, db.Bot) (runtime.StartLimits, string) {
	return runtime.StartLimits{MaxOutputTokens: 8192, MaxTurnCostMicrousd: 5_000_000}, ""
}
func (noPreflight) SandboxAvailable(context.Context) bool { return true }
func (noPreflight) KeyReady(context.Context, db.Bot, db.Project, runtime.StartLimits) string {
	return ""
}

type rig struct {
	t         *testing.T
	store     *db.CoreStore
	raw       *sql.DB
	rt        *runtime.Runtime
	native    *runtime.Native
	ports     *Ports
	http      *portstest.FakeAPIHTTP
	calls     atomic.Int32
	tools     *countingTools
	window    *window
	events    *events
	published atomic.Int32
	keyFile   string
	cfg       atomic.Pointer[config.Config]
	races     sync.Map
	pending   sync.Map
	delivery  sync.Map
	respond   atomic.Pointer[func(n int32, req *http.Request) string]
	shutdown  context.CancelFunc
}

func newRig(t *testing.T) *rig {
	t.Helper()
	store, path := testdb.ShadowStore(t, seedSQL)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{t: t, store: store, raw: raw, tools: &countingTools{}, window: &window{}, events: &events{}, keyFile: filepath.Join(t.TempDir(), "synthetic-key")}
	g.writeKey("synthetic-first")
	cost := uint64(5_000_000)
	cfg := config.Config{}
	cfg.ClaudeAPI.Enabled, cfg.ClaudeAPI.KeyFile, cfg.ClaudeAPI.APIBot = true, g.keyFile, config.DefaultAPIBotCfg()
	cfg.ClaudeAPI.APIBot.Enabled, cfg.ClaudeAPI.APIBot.MaxTurnCostMicrousd = true, &cost
	g.cfg.Store(&cfg)
	g.http = &portstest.FakeAPIHTTP{Handle: func(req *http.Request) (*http.Response, error) {
		n := g.calls.Add(1)
		body := textReply
		if fn := g.respond.Load(); fn != nil {
			body = (*fn)(n, req)
		}
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	g.shutdown = cancel
	gate := runtime.NewStartupGate()
	g.rt = runtime.New(runtime.Config{Store: store, Shutdown: ctx, Gate: gate, ShutdownJoinTimeout: waitLimit, Race: func(point, id string) {
		if fn, ok := g.races.LoadAndDelete(point + "|" + id); ok {
			fn.(func())()
		}
	}})
	gate.Barrier(context.Background(), runtime.RecoverySteps{
		Recovery: &runtime.Recovery{Runtime: g.rt, Store: store, StartupReady: func() bool { return false }},
		Bots:     func(ctx context.Context) (bool, error) { return runtime.HasAPIBots(ctx, store) },
		Shutdown: g.rt.ShuttingDown,
	})
	if !g.rt.Ready() {
		t.Fatal("the fixture boot must open the API gate")
	}
	g.ports, err = New(Deps{
		Runtime: g.rt, Store: store, HTTP: g.http, Clock: portstest.NewFakeClock(1_700_000_000_000), Events: g.events,
		Config: func(context.Context) (config.Config, error) { return *g.cfg.Load(), nil },
		ReadKey: func(_ context.Context, path string) (string, error) {
			b, err := os.ReadFile(path)
			return string(b), err
		},
		Tools: func(context.Context, db.Bot, db.Project, config.APIBotLimits) (runner.Tools, error) {
			return g.tools, nil
		},
		SystemText:     func(context.Context, db.Bot, db.Project, string) string { return "fixture system" },
		WebAccess:      func(context.Context, config.Config, db.Bot, db.Project) (bool, bool) { return false, false },
		ReadAttachment: func(context.Context, string) (string, []byte, error) { return "", nil, os.ErrNotExist },
		Hooks: Hooks{DeliveryLostAck: func(turn string) bool {
			_, ok := g.delivery.LoadAndDelete(turn)
			return ok
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	g.native, err = runtime.NewNative(runtime.NativeDeps{Runtime: g.rt, Store: store, Locks: appstate.NewBotLocks(), Stopper: noStopper{}, Preflight: noPreflight{},
		Hooks: runtime.NativeHooks{PendingLostAck: func(crid string) bool {
			_, ok := g.pending.LoadAndDelete(crid)
			return ok
		}},
		Prompt: runtime.PromptDeps{Maintenance: g.window, Attachments: noAttachments{}, Ports: g.ports,
			Compose: func(text string, _ *string) string { return text },
			Publish: func(context.Context, string, string) { g.published.Add(1) }}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		g.races.Range(func(k, _ any) bool { g.races.Delete(k); return true })
		cancel()
		g.native.Close()
		g.waitFor("runners to exit", func() bool { return g.rt.ControlCount() == 0 || !g.anyLive() })
		raw.Close()
	})
	return g
}

func (g *rig) anyLive() bool {
	rows, err := g.raw.Query("SELECT r.bot_id,t.run_id,t.id FROM turns t JOIN runs r ON r.id=t.run_id")
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var k runtime.FullKey
		if rows.Scan(&k.BotID, &k.RunID, &k.TurnID) == nil && g.rt.Live(context.Background(), k) {
			return true
		}
	}
	return false
}

func (g *rig) writeKey(value string) {
	g.t.Helper()
	if err := os.WriteFile(g.keyFile, []byte(value), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) exec(query string, args ...any) {
	g.t.Helper()
	if _, err := g.raw.Exec(query, args...); err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) text(query string, args ...any) string {
	g.t.Helper()
	var out sql.NullString
	if err := g.raw.QueryRow(query, args...).Scan(&out); err != nil && err != sql.ErrNoRows {
		g.t.Fatal(err)
	}
	return out.String
}

func (g *rig) count(query string, args ...any) int {
	g.t.Helper()
	var n int
	if err := g.raw.QueryRow(query, args...).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

func (g *rig) waitFor(what string, cond func() bool) {
	g.t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			g.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (g *rig) startBot(bot string) string {
	g.t.Helper()
	run := "run-" + bot
	g.exec("INSERT INTO bots(id,project_id,name,kind,effort,hook_token,created_at) VALUES(?,'p',?,'claude-api','high','fixture',?)", bot, bot, db.Now())
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES(?,?,'running',?)", run, bot, db.Now())
	return run
}

func (g *rig) prompt(bot, text, crid string) (ports.PromptOut, error) {
	return PromptAPI{Native: g.native}.APINativePromptTTL(context.Background(), bot, text, crid, 300, nil, nil)
}

func (g *rig) hold(point, id string) (entered chan struct{}, release func()) {
	entered = make(chan struct{})
	gate := make(chan struct{})
	g.races.Store(point+"|"+id, func() {
		close(entered)
		<-gate
	})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	g.t.Cleanup(release)
	return entered, release
}

func (g *rig) await(ch <-chan struct{}, what string) {
	g.t.Helper()
	select {
	case <-ch:
	case <-time.After(waitLimit):
		g.t.Fatalf("timed out waiting for %s", what)
	}
}

func (g *rig) turnStatus(turn string) string {
	return g.text("SELECT status FROM turns WHERE id=?", turn)
}
