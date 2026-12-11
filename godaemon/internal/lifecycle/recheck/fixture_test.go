package recheck

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	claudeIdle       = "❯ Work\n⏺ Done\n✻ Cooked for 2s\n──────\n❯\n──────\n"
	claudeBusy       = "❯ Work\n✻ Drizzling… (1m 24s · ↓ 6.2k tokens)\n──────\n❯\n──────\n"
	codexIdle        = "› Reply with PONG\n\n• PONG\n\n› \n\n  gpt-6.1-sol default · /tmp/x\n"
	codexBusy        = "› go\n\n• Working (12s • esc to interrupt)\n\n› \n\n  gpt-6.1-sol default · /tmp/x\n"
	grokIdle         = "╭────────────────────────────────╮\n│ ❯                              │\n╰────────────────────────────────╯\n"
	agyIdle          = "Antigravity CLI\n────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts · Gemini\n"
	agyBackground    = "Antigravity CLI\n────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts · 1 background tasks · /tasks\n"
	agyDead          = "Antigravity CLI\nWaiting for the fixture result\n^[[27u\n"
	claudeDraft      = "──────\n❯ draft\n──────\n"
	claudePermPrompt = "────────────────────────────────\n Bash command\n echo fixture\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n Esc to cancel\n"
)

type fakeAgyDialogs struct{ dialog, help, survey bool }

func (f fakeAgyDialogs) BlockingDialog(string) (string, bool) { return "x", f.dialog }
func (f fakeAgyDialogs) ShortcutsHelpOpen(string) bool        { return f.help }
func (f fakeAgyDialogs) FeedbackSurveyOpen(string) bool       { return f.survey }

type fakeClaude struct{}

func (fakeClaude) ClaudeIdleEvidence(_ ports.RunID, screen *string, background *uint32) observed.Evidence {
	if screen == nil {
		return observed.EvidenceUnknown
	}
	if (background != nil && *background > 0) || strings.Contains(*screen, "tokens)") {
		return observed.EvidenceWorking
	}
	if background == nil {
		return observed.EvidenceUnknown
	}
	return observed.EvidenceIdle
}

func screens(agy fakeAgyDialogs, comp *compacting.Tracker) DefaultScreens {
	if comp == nil {
		comp = compacting.New()
	}
	return DefaultScreens{ClaudeParser: claude.NewParser(), Agy: agy, Claude: fakeClaude{}, Compacting: comp, Clock: portstest.NewFakeClock(ports.UnixMillis(time.Now().UnixMilli()))}
}

type fakeAgy struct {
	mu   sync.Mutex
	live map[string]agybusy.LiveState
	held bool
	err  error
}

func (f *fakeAgy) LiveState(run ports.RunID) (agybusy.LiveState, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.live[string(run)]
	return s, ok
}

func (f *fakeAgy) IsHeldStored(context.Context, db.Run, ports.TurnID) (bool, error) {
	return f.held, f.err
}

type fakeJobs struct {
	known map[string]uint32
	hook  uint32
}

func (f fakeJobs) Known(run string) (uint32, bool) {
	n, ok := f.known[run]
	return n, ok
}
func (f fakeJobs) HookJobs(string) uint32 { return f.hook }

type paneState struct {
	info   *herdr.PaneInfo
	agent  *herdr.AgentInfo
	screen herdr.PaneRead
}

type fakeClient struct {
	mu      sync.Mutex
	states  []paneState
	reads   int
	calls   []string
	readErr error
	current bool
}

func (c *fakeClient) state() paneState {
	i := min(c.reads, len(c.states)-1)
	return c.states[i]
}

func (c *fakeClient) PaneGet(context.Context, string) (*herdr.PaneInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "pane.get")
	return c.state().info, nil
}

func (c *fakeClient) AgentGet(context.Context, string) (*herdr.AgentInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "agent.get")
	return c.state().agent, nil
}

func (c *fakeClient) ReadStyledSnapshot(context.Context, string, string, uint32) (herdr.PaneRead, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "pane.read")
	s := c.state()
	c.reads++
	if c.readErr != nil {
		return herdr.PaneRead{}, c.readErr
	}
	return s.screen, nil
}

func (c *fakeClient) FenceIsCurrentNow() bool { return c.current }

type fakeClients struct {
	client *fakeClient
	err    error
}

func (f fakeClients) ClientForRun(context.Context, db.Run) (Client, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.client, nil
}

func status(s herdr.AgentStatus) *herdr.AgentStatus { return &s }

func strp(s string) *string { return &s }

func paneOf(kind string, st herdr.AgentStatus, text string) paneState {
	k := kind
	return paneState{
		info:   &herdr.PaneInfo{PaneID: "p1", AgentStatus: status(st)},
		agent:  &herdr.AgentInfo{Agent: &k, PaneID: "p1", TerminalID: strp("terminal-r"), AgentStatus: st},
		screen: herdr.PaneRead{PaneID: "p1", Source: "visible", Format: "text", Text: text, Revision: 1},
	}
}

const seed = `INSERT INTO projects(id,path,label,created_at) VALUES('p','/tmp/p','p','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b','p','b','claude','tok','t');
INSERT INTO conversations(id,bot_id,created_at) VALUES('c','b','t');
INSERT INTO runs(id,bot_id,state,agent_status,pane_id,terminal_id,started_at) VALUES('r','b','running','idle','p1','terminal-r','t');`

type env struct {
	store  *db.CoreStore
	client *fakeClient
	agy    *fakeAgy
	obs    *Observer
}

func newEnv(t *testing.T, kind string, st herdr.AgentStatus, text string, extra string) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed+extra)
	e := &env{store: store, client: &fakeClient{states: []paneState{paneOf(kind, st, text)}, current: true}, agy: &fakeAgy{live: map[string]agybusy.LiveState{}}}
	e.obs = &Observer{Store: store, Clients: fakeClients{client: e.client}, Agy: e.agy, Jobs: fakeJobs{known: map[string]uint32{"r": 0}},
		Screens: screens(fakeAgyDialogs{}, nil), SampleGap: time.Millisecond}
	return e
}

func (e *env) run(t *testing.T) db.Run {
	t.Helper()
	r, err := RunByID(context.Background(), e.store, "r")
	if err != nil || r == nil {
		t.Fatalf("run: %v %v", r, err)
	}
	return *r
}

func (e *env) observe(t *testing.T, kind string) (Observed, error) {
	t.Helper()
	return e.obs.Observe(context.Background(), Bot{ID: "b", Kind: kind}, e.run(t))
}

func (e *env) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if err := e.store.Write(context.Background(), func(c db.CoreConn) error {
		_, err := c.ExecContext(context.Background(), q, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

var errBoom = errors.New("boom")

func dbRun(term, session *string) db.Run {
	return db.Run{ID: "r", TerminalID: term, NativeSessionID: session}
}
