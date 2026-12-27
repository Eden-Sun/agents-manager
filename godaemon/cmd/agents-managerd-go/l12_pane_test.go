package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const l12Rule = "─────────────────────────────────────────────"

type l12Pane struct {
	*portstest.FakeHerdrPort
	mu         sync.Mutex
	reads      int
	composer   string
	transcript []string
	sent       []string
	typed      []string
	onTyped    func()
	hideEcho   bool
	log        string
	tail       string
	fixed      map[string]string
	hint       string
	codex      bool
	keyed      []string
	onKeys     func(before bool, keys []string)
	onAgent    func()
}

func (p *l12Pane) screen(pane string, source ports.PaneReadSource) ports.HerdrPaneRead {
	p.mu.Lock()
	defer p.mu.Unlock()
	if text, ok := p.fixed[pane]; ok {
		return ports.HerdrPaneRead{PaneID: pane, Source: string(source), Format: "ansi", Text: text}
	}
	p.reads++
	var b strings.Builder
	if p.codex {
		for _, l := range p.transcript {
			b.WriteString("› " + l + "\n\n")
		}
		fmt.Fprintf(&b, "› %s\n\n  gpt-6.3-astra high · ~/project\n", p.composer)
		return ports.HerdrPaneRead{PaneID: pane, Source: string(source), Format: "ansi", Text: b.String()}
	}
	for _, l := range p.transcript {
		b.WriteString("❯ " + l + "\n")
	}
	if p.tail != "" && p.hint != "" && p.composer == "" {
		fmt.Fprintf(&b, "%s\n%s\n\x1b[38;5;8m❯\x1b[0m \x1b[2m%s\x1b[0m\n%s\n", p.tail, l12Rule, p.hint, l12Rule)
		return ports.HerdrPaneRead{PaneID: pane, Source: string(source), Format: "ansi", Text: b.String()}
	}
	if p.tail != "" {
		fmt.Fprintf(&b, "%s\n%s\n❯ %s\n%s\n", p.tail, l12Rule, p.composer, l12Rule)
		return ports.HerdrPaneRead{PaneID: pane, Source: string(source), Format: "ansi", Text: b.String()}
	}
	fmt.Fprintf(&b, "✻ Crunching… (%ds · esc to interrupt)\n%s\n❯ %s\n%s\n  user. | proj | OP5 61%% | 5h:53%%(rst 2h 35m) | 7d:95%%\n", p.reads, l12Rule, p.composer, l12Rule)
	return ports.HerdrPaneRead{PaneID: pane, Source: string(source), Format: "ansi", Text: b.String()}
}

func (p *l12Pane) PaneRead(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, source ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	return p.screen(pane, source), nil
}

func (p *l12Pane) PaneReadANSI(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, source ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	return p.screen(pane, source), nil
}

func (p *l12Pane) PaneSize(context.Context, ports.HostFence, ports.SessionID, string) (ports.HerdrLayoutPane, bool, error) {
	return ports.HerdrLayoutPane{Cols: 120, Rows: 40}, true, nil
}

func (p *l12Pane) PaneWaitForOutput(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, source ports.PaneReadSource, _ uint32, needle string, _ time.Duration) (bool, error) {
	return needle != "" && strings.Contains(p.screen(pane, source).Text, needle), nil
}

func (p *l12Pane) PaneSendText(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	p.composer += text
	p.typed = append(p.typed, text)
	hook := p.onTyped
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

func (p *l12Pane) PaneSendKeys(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string, keys []string) error {
	return p.press(ctx, keys)
}

func (p *l12Pane) AgentSendKeys(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string, keys []string) error {
	return p.press(ctx, keys)
}

func (p *l12Pane) AgentGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, target string) (*ports.HerdrAgentInfo, error) {
	a, err := p.FakeHerdrPort.AgentGet(ctx, fence, session, target)
	p.mu.Lock()
	hook := p.onAgent
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	return a, err
}

func (p *l12Pane) press(ctx context.Context, keys []string) error {
	p.mu.Lock()
	hook := p.onKeys
	p.mu.Unlock()
	if hook != nil {
		hook(true, keys)
		defer hook(false, keys)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.applyKeys(keys)
}

func (p *l12Pane) applyKeys(keys []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range keys {
		p.keyed = append(p.keyed, strings.ToLower(k))
	}
	if slices.Contains(keys, "tab") && p.composer == "" {
		p.composer, p.hint = p.hint, ""
	}
	if slices.ContainsFunc(keys, func(k string) bool { return strings.EqualFold(k, "enter") }) && p.composer != "" {
		p.sent = append(p.sent, p.composer)
		if p.log != "" {
			entry, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": p.composer}})
			if err != nil {
				return err
			}
			f, err := os.OpenFile(p.log, os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			defer f.Close()
			if _, err := f.Write(append(entry, '\n')); err != nil {
				return err
			}
		}
		if !p.hideEcho {
			p.transcript = append(p.transcript, p.composer)
		}
		p.composer = ""
	}
	return nil
}

func (p *l12Pane) edit(fn func(*l12Pane)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn(p)
}

func (p *l12Pane) got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

const l12Seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, inject_hooks, hook_token, created_at) VALUES ('b','p','l3','claude',1,'h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, herdr_session, pane_typed, started_at) VALUES ('r','b','running','idle','%1','l3','default',1,'2026-12-12T00:00:00.000Z');
`

type l12Clock struct {
	ports.Clock
	long *portstest.FakeClock
	mu   sync.Mutex
	skew time.Duration
	held []time.Duration

	brisk time.Duration
}

const l12Long = 900 * time.Millisecond

func (c *l12Clock) ahead() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.skew
}

func (c *l12Clock) Now() time.Time { return c.Clock.Now().Add(c.ahead()) }

func (c *l12Clock) NowUnixMS() ports.UnixMillis {
	return c.Clock.NowUnixMS() + c.ahead().Milliseconds()
}

func (c *l12Clock) MonoNow() ports.MonoTime {
	return c.Clock.MonoNow() + ports.MonoTime(c.ahead())
}

func (c *l12Clock) Since(t ports.MonoTime) time.Duration {
	return time.Duration(c.MonoNow() - t)
}

func (c *l12Clock) NewTimer(d time.Duration) ports.Timer {
	c.mu.Lock()
	brisk := c.brisk
	c.mu.Unlock()
	if d < brisk {
		return c.Clock.NewTimer(d / 10)
	}
	if d < l12Long {
		return c.Clock.NewTimer(d)
	}
	t := c.long.NewTimer(d)
	c.mu.Lock()
	c.held = append(c.held, d)
	c.mu.Unlock()
	return t
}

func (c *l12Clock) hurry() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.brisk = 3 * time.Second
}

func (c *l12Clock) After(d time.Duration) <-chan time.Time { return c.NewTimer(d).C() }

func (c *l12Clock) Sleep(ctx context.Context, d time.Duration) error {
	t := c.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *l12Clock) count(d time.Duration) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, h := range c.held {
		if h == d {
			n++
		}
	}
	return n
}

func (c *l12Clock) pass(d time.Duration) {
	c.mu.Lock()
	c.skew += d
	c.mu.Unlock()
	c.long.Advance(d)
}

type l12Locks struct {
	ports.BotLock
	mu       sync.Mutex
	asked    int
	released int
	onLocked func()
}

type l12Guard struct {
	ports.BotLockGuard
	l *l12Locks
}

func (l *l12Locks) LockBot(ctx context.Context, bot ports.BotID) (ports.BotLockGuard, error) {
	l.mu.Lock()
	l.asked++
	l.mu.Unlock()
	g, err := l.BotLock.LockBot(ctx, bot)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	hook := l.onLocked
	l.mu.Unlock()
	if hook != nil {
		hook()
	}
	return &l12Guard{g, l}, nil
}

func (g *l12Guard) Unlock() {
	g.BotLockGuard.Unlock()
	g.l.mu.Lock()
	g.l.released++
	g.l.mu.Unlock()
}

func (l *l12Locks) counts() (asked, released int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asked, l.released
}

type l12World struct {
	*core
	locks *l12Locks
	pane  *l12Pane
	clock *l12Clock
	hosts *portstest.FakeHostRuntime
	fence ports.HostFence
}

func l12Build(t *testing.T, opts options) *l12World {
	t.Helper()
	w := &l12World{pane: &l12Pane{FakeHerdrPort: portstest.NewFakeHerdrPort(portstest.NewCallLog())}}
	saved := domains
	defer func() { domains = saved }()
	at := slices.IndexFunc(saved, func(d domain) bool { return d.name == "hosts" })
	before := domain{"l12 ports", func(c *core) error {
		w.locks = &l12Locks{BotLock: c.rt.BotLock}
		w.clock = &l12Clock{Clock: c.rt.Clock, long: portstest.NewFakeClock(c.rt.Clock.NowUnixMS())}
		c.rt.Clock, c.rt.HerdrPort, c.rt.BotLock = w.clock, w.pane, w.locks
		return nil
	}}
	after := domain{"l12 hosts", func(c *core) error {
		fence, err := c.hosts.auth.CurrentFence(context.Background(), "local")
		if err != nil || fence == nil {
			return fmt.Errorf("no local fence: %v", err)
		}
		w.fence = *fence
		w.hosts = portstest.NewFakeHostRuntime(portstest.NewCallLog())
		w.hosts.SetFence("local", *fence)
		w.hosts.SetConnected(*fence, hostwire.DefaultSession, true)
		c.rt.HostRuntime = w.hosts
		return nil
	}}
	domains = slices.Insert(slices.Insert(slices.Clone(saved), at+1, after), at, before)
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.state.Stop()
		c.conn.Close()
	})
	w.core = c
	return w
}

func l12Core(t *testing.T, seed string) *l12World {
	t.Helper()
	w := l12Build(t, shadowOptions(t))
	l12Exec(t, w.core, l12Seed+seed)
	return w
}

func l12Stop(t *testing.T, w *l12World) {
	t.Helper()
	w.state.Stop()
	if left := w.state.Background.WaitFor(20 * time.Second); len(left) != 0 {
		t.Fatalf("still running after the shutdown: %q", left)
	}
}

func l12Restart(t *testing.T, old *l12World) *l12World {
	t.Helper()
	opts := shadowOptions(t)
	if err := os.Remove(opts.shadowDB); err != nil {
		t.Fatal(err)
	}
	l12DDL(t, old.core, "VACUUM INTO '"+opts.shadowDB+"'")
	return l12Build(t, opts)
}

func l12Transcript(t *testing.T, w *l12World) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l12Exec(t, w.core, "UPDATE runs SET native_session_id='sess', transcript_path=? WHERE id='r'", path)
	w.lcSend.peers.LocalTranscriptAllowed = func(_ context.Context, _ db.Bot, got string) bool { return got == path }
	w.pane.edit(func(p *l12Pane) { p.log = path })
	return path
}

func l12Want(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %q, want %q", what, got, want)
	}
}

func l12Exec(t *testing.T, c *core, stmt string, args ...any) {
	t.Helper()
	ctx := context.Background()
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func l12Rows(t *testing.T, c *core, query string, args ...any) []string {
	t.Helper()
	var out []string
	if err := c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query, args...)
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
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func l12DDL(t *testing.T, c *core, stmt string) {
	t.Helper()
	file := l12Rows(t, c, "SELECT file FROM pragma_database_list WHERE name='main'")[0]
	raw, err := sql.Open("sqlite", "file:"+file+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

func l12Until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never happened: " + what)
		}
	}
}
