package recheck

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	observe "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/recheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	claudeIdle    = "❯ Work\n⏺ Done\n✻ Cooked for 2s\n──────\n❯\n──────\n"
	claudeBusy    = "❯ Work\n✻ Drizzling… (1m 24s · ↓ 6.2k tokens)\n──────\n❯\n──────\n"
	codexIdle     = "› Reply with PONG\n\n• PONG\n\n› \n\n  gpt-6.1-sol default · /tmp/x\n"
	codexBusy     = "› go\n\n• Working (12s • esc to interrupt)\n\n› \n\n  gpt-6.1-sol default · /tmp/x\n"
	grokIdle      = "╭────────────────────────────────╮\n│ ❯                              │\n╰────────────────────────────────╯\n"
	agyIdle       = "Antigravity CLI\n────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts · Gemini\n"
	agyBackground = "Antigravity CLI\n────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts · 1 background tasks · /tasks\n"
	agyDead       = "Antigravity CLI\nWaiting for the fixture result\n^[[27u\n"
)

type noDialogs struct{}

func (noDialogs) BlockingDialog(string) (string, bool) { return "", false }
func (noDialogs) ShortcutsHelpOpen(string) bool        { return false }
func (noDialogs) FeedbackSurveyOpen(string) bool       { return false }

type claudeEvidence struct{}

func (claudeEvidence) ClaudeIdleEvidence(_ ports.RunID, screen *string, background *uint32) observed.Evidence {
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

type pane struct {
	info   *herdr.PaneInfo
	agent  *herdr.AgentInfo
	screen herdr.PaneRead
}

type client struct {
	mu      sync.Mutex
	pane    pane
	calls   []string
	readErr error
}

func (c *client) note(m string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, m)
}

func (c *client) snapshot() pane {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pane
}

func (c *client) set(fn func(*pane)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fn(&c.pane)
}

func (c *client) PaneGet(context.Context, string) (*herdr.PaneInfo, error) {
	c.note("pane.get")
	return c.snapshot().info, nil
}

func (c *client) AgentGet(context.Context, string) (*herdr.AgentInfo, error) {
	c.note("agent.get")
	return c.snapshot().agent, nil
}

func (c *client) ReadStyledSnapshot(context.Context, string, string, uint32) (herdr.PaneRead, error) {
	c.note("pane.read")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.readErr != nil {
		return herdr.PaneRead{}, c.readErr
	}
	return c.pane.screen, nil
}

func (c *client) FenceIsCurrentNow() bool { return true }

func (c *client) methods() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

type clients struct{ c *client }

func (f clients) ClientForRun(context.Context, db.Run) (observe.Client, error) { return f.c, nil }

type agy struct {
	mu   sync.Mutex
	live map[string]agybusy.LiveState
	held map[string]bool
}

func (a *agy) LiveState(run ports.RunID) (agybusy.LiveState, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.live[string(run)]
	return s, ok
}

func (a *agy) IsHeldStored(_ context.Context, _ db.Run, turn ports.TurnID) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.held[string(turn)], nil
}

type jobs struct {
	mu    sync.Mutex
	known map[string]uint32
	dur   map[string]lcaux.BackgroundDuration
}

func (j *jobs) Known(run string) (uint32, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	n, ok := j.known[run]
	return n, ok
}

func (j *jobs) HookJobs(string) uint32 { return 0 }

func (j *jobs) Duration(run string) (lcaux.BackgroundDuration, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	d, ok := j.dur[run]
	return d, ok
}

func (j *jobs) setKnown(run string, n *uint32) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if n == nil {
		delete(j.known, run)
		return
	}
	j.known[run] = *n
}

type hosts struct {
	mu        sync.Mutex
	connected bool
	drainErr  error
	drains    int
}

func (h *hosts) Connected(context.Context, string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.connected
}

func (h *hosts) DrainRemote(context.Context, string, string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drains++
	return h.drainErr
}

type inbox struct {
	mu     sync.Mutex
	wakes  int
	worker func()
}

func (i *inbox) Wake() {
	i.mu.Lock()
	i.wakes++
	w := i.worker
	i.mu.Unlock()
	if w != nil {
		w()
	}
}

func (i *inbox) start(w func()) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.worker = w
}

type reconciler struct {
	mu    sync.Mutex
	calls int
	pass  func()
	err   error
}

func (r *reconciler) ReconcileHostForRecheck(context.Context, string) error {
	r.mu.Lock()
	r.calls++
	pass := r.pass
	r.mu.Unlock()
	if pass != nil {
		pass()
	}
	return r.err
}

type pollers struct {
	mu    sync.Mutex
	next  int
	armed map[ports.RunID]int
	args  []string
}

func (p *pollers) Has(run ports.RunID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.armed[run]
	return ok
}

func (p *pollers) ArmProgress(_ context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next++
	p.armed[run] = p.next
	p.args = append(p.args, string(run)+" "+string(bot)+" "+string(turn))
}

func (p *pollers) calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.args...)
}

func (p *pollers) id(run ports.RunID) (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	id, ok := p.armed[run]
	return id, ok
}

type queue struct {
	mu      sync.Mutex
	flushes map[ports.BotID]int
}

func (q *queue) ScheduleFlushQueued(bot ports.BotID) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.flushes[bot]++
}

func (q *queue) take(bot ports.BotID) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := q.flushes[bot]
	delete(q.flushes, bot)
	return n
}

type emits struct {
	mu   sync.Mutex
	bots []string
}

func (e *emits) EmitBotStatus(_ context.Context, bot string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.bots = append(e.bots, bot)
}

type echo struct {
	mu    sync.Mutex
	calls []string
}

func (e *echo) RestoreAgyEcho(_ context.Context, host string, _ db.Run, pane string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, host+":"+pane)
}

func (e *echo) seen() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.calls...)
}

type fixture struct {
	t        *testing.T
	store    *db.CoreStore
	client   *client
	agy      *agy
	jobs     *jobs
	hosts    *hosts
	inbox    *inbox
	recon    *reconciler
	pollers  *pollers
	queue    *queue
	emits    *emits
	echo     *echo
	warnings *observe.ComposerWarnings
	locks    *appstate.BotLocks
	obs      *observe.Observer
	r        *Runner
	turns    int
}

func strp(s string) *string { return &s }

func u32(n uint32) *uint32 { return &n }

func newFixture(t *testing.T, kind, status, screen string) *fixture {
	t.Helper()
	seed := `INSERT INTO projects(id,path,label,created_at) VALUES('p','/tmp/p','p','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b','p','recheck','` + kind + `','tok','t');
INSERT INTO conversations(id,bot_id,created_at) VALUES('c','b','t');
INSERT INTO runs(id,bot_id,state,agent_status,pane_id,terminal_id,started_at) VALUES('r','b','running','` + status + `','p1','terminal-r','t');`
	store, _ := testdb.ShadowStore(t, seed)
	st := herdr.AgentStatus(status)
	k := kind
	f := &fixture{t: t, store: store,
		client:   &client{pane: pane{info: &herdr.PaneInfo{PaneID: "p1", AgentStatus: &st}, agent: &herdr.AgentInfo{Agent: &k, PaneID: "p1", TerminalID: strp("terminal-r"), AgentStatus: st}, screen: herdr.PaneRead{PaneID: "p1", Source: "visible", Format: "text", Text: screen, Revision: 1}}},
		agy:      &agy{live: map[string]agybusy.LiveState{}, held: map[string]bool{}},
		jobs:     &jobs{known: map[string]uint32{"r": 0}, dur: map[string]lcaux.BackgroundDuration{}},
		hosts:    &hosts{connected: true},
		inbox:    &inbox{},
		recon:    &reconciler{},
		pollers:  &pollers{armed: map[ports.RunID]int{}},
		queue:    &queue{flushes: map[ports.BotID]int{}},
		emits:    &emits{},
		echo:     &echo{},
		warnings: observe.NewComposerWarnings(),
		locks:    appstate.NewBotLocks(),
	}
	f.obs = &observe.Observer{Store: store, Clients: clients{f.client}, Agy: f.agy, Jobs: f.jobs,
		Screens: observe.DefaultScreens{ClaudeParser: claude.NewParser(), Agy: noDialogs{}, Claude: claudeEvidence{}, Compacting: compacting.New(),
			Clock: portstest.NewFakeClock(ports.UnixMillis(time.Now().UnixMilli()))},
		SampleGap: time.Millisecond}
	f.r = &Runner{Store: store, Locks: f.locks, Observer: f.obs, Warnings: f.warnings, Hosts: f.hosts, HookInbox: f.inbox, Reconcile: f.recon,
		Pollers: f.pollers, Queue: f.queue, Emit: f.emits, Jobs: f.jobs, Echo: f.echo,
		HookWait: 300 * time.Millisecond, Tick: 10 * time.Millisecond}
	return f
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	if err := f.store.Write(context.Background(), func(c db.CoreConn) error {
		_, err := c.ExecContext(context.Background(), q, args...)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) turn(status, delivery string, retries int) string {
	f.t.Helper()
	f.turns++
	id := "t" + string(rune('0'+f.turns))
	var run any = "r"
	if status == "queued" {
		run = nil
	}
	awaits := 0
	if status == "queued" {
		awaits = 1
	}
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at,flush_retries,awaits_idle) VALUES(?,?,?,'web',?,?,?,?,?)",
		id, "c", run, status, delivery, "2026-12-10T00:00:0"+string(rune('0'+f.turns))+".000Z", retries, awaits)
	return id
}

func (f *fixture) check() map[string]any {
	f.t.Helper()
	for range 40 {
		out, err := f.r.Recheck(context.Background(), "b")
		if err == nil {
			return asJSON(f.t, out)
		}
		if !isReason(err, ports.LcConflict, "recheck_busy") {
			f.t.Fatalf("recheck: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.t.Fatal("the bot lock stayed held for two seconds")
	return nil
}

func asJSON(t *testing.T, out core.RecheckResult) map[string]any {
	t.Helper()
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *fixture) rows() []string {
	f.t.Helper()
	var out []string
	err := f.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), `SELECT 'turn '||id||' '||status||' '||delivery||' '||COALESCE(completed_at,'-')||' '||COALESCE(delivered_at,'-')||' '||flush_retries FROM turns
             UNION ALL SELECT 'message '||id||' '||role||' '||content FROM messages ORDER BY 1`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) turnStatus(id string) string {
	f.t.Helper()
	var s string
	if err := f.store.Read(func(q db.CoreConn) error {
		return queryRow(context.Background(), q, "SELECT status FROM turns WHERE id=?", []any{id}, &s)
	}); err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fixture) assertNoKeys() {
	f.t.Helper()
	n := 0
	for _, m := range f.client.methods() {
		if m == "pane.get" {
			n++
		}
	}
	if n < 2 {
		f.t.Fatalf("expected two samples: %v", f.client.methods())
	}
}

func isReason(err error, kind ports.LcErrorKind, reason string) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == kind && (lc.Body["reason"] == reason || lc.Body["error"] == reason)
}

func eqRows(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

var errBoom = errors.New("boom")

func isKindMsg(err error, kind ports.LcErrorKind, msg string) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == kind && lc.Message == msg
}

var _ core.Rechecker = (*Runner)(nil)
