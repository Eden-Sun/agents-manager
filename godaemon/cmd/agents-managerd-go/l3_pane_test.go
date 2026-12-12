package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const l3Rule = "─────────────────────────────────────────────"

type l3Pane struct {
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
	broken     string
	fixed      map[string]string
}

func (p *l3Pane) screen(pane string, source ports.PaneReadSource) ports.HerdrPaneRead {
	p.mu.Lock()
	defer p.mu.Unlock()
	if text, ok := p.fixed[pane]; ok {
		return ports.HerdrPaneRead{PaneID: pane, Source: string(source), Format: "ansi", Text: text}
	}
	p.reads++
	var b strings.Builder
	for _, l := range p.transcript {
		b.WriteString("❯ " + l + "\n")
	}
	fmt.Fprintf(&b, "✻ Crunching… (%ds · esc to interrupt)\n%s\n❯ %s\n%s\n  user. | proj | OP5 61%% | 5h:53%%(rst 2h 35m) | 7d:95%%\n", p.reads, l3Rule, p.composer, l3Rule)
	return ports.HerdrPaneRead{PaneID: pane, Source: string(source), Format: "ansi", Text: b.String()}
}

func (p *l3Pane) PaneRead(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, source ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	return p.screen(pane, source), nil
}

func (p *l3Pane) PaneReadANSI(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, source ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	return p.screen(pane, source), nil
}

func (p *l3Pane) PaneSize(context.Context, ports.HostFence, ports.SessionID, string) (ports.HerdrLayoutPane, bool, error) {
	return ports.HerdrLayoutPane{Cols: 120, Rows: 40}, true, nil
}

func (p *l3Pane) PaneWaitForOutput(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, source ports.PaneReadSource, _ uint32, needle string, _ time.Duration) (bool, error) {
	return needle != "" && strings.Contains(p.screen(pane, source).Text, needle), nil
}

func (p *l3Pane) PaneSendText(_ context.Context, _ ports.HostFence, _ ports.SessionID, _, text string) error {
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

func (p *l3Pane) PaneSendKeys(_ context.Context, _ ports.HostFence, _ ports.SessionID, _ string, keys []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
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

func (p *l3Pane) edit(fn func(*l3Pane)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn(p)
}

func (p *l3Pane) got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

type l3Reader struct{ pane *l3Pane }

func (l3Reader) PortMode() ports.Mode { return ports.ModeReplay }

func (r l3Reader) ReadRunPane(_ context.Context, _ ports.BotID, _ *ports.SessionID, pane string, source ports.PaneReadSource, _ uint32) (*string, error) {
	if pane == r.pane.broken {
		return nil, errors.New("pane.read refused")
	}
	text := r.pane.screen(pane, source).Text
	return &text, nil
}

func (r l3Reader) ReadStyledRunPane(ctx context.Context, bot ports.BotID, session *ports.SessionID, pane string, source ports.PaneReadSource, lines uint32) (*string, error) {
	return r.ReadRunPane(ctx, bot, session, pane, source, lines)
}

const l3Seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, inject_hooks, hook_token, created_at) VALUES ('b','p','l3','claude',1,'h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, herdr_session, pane_typed, started_at) VALUES ('r','b','running','idle','%1','l3','test',1,'2026-12-12T00:00:00.000Z');
`

func l3Core(t *testing.T, seed string) (*core, *l3Pane) {
	t.Helper()
	c := shadowCore(t, nil)
	l3Exec(t, c, l3Seed+seed)
	return c, l3Attach(c)
}

func l3Restart(t *testing.T, c *core) (*core, *l3Pane) {
	t.Helper()
	opts := shadowOptions(t)
	if err := os.Remove(opts.shadowDB); err != nil {
		t.Fatal(err)
	}
	l3DDL(t, c, "VACUUM INTO '"+opts.shadowDB+"'")
	c.state.Stop()
	again, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		again.state.Stop()
		again.conn.Close()
	})
	return again, l3Attach(again)
}

func l3Transcript(t *testing.T, c *core, p *l3Pane) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l3Exec(t, c, "UPDATE runs SET native_session_id='sess', transcript_path=? WHERE id='r'", path)
	c.lcSend.peers.LocalTranscriptAllowed = func(_ context.Context, _ db.Bot, got string) bool { return got == path }
	p.edit(func(p *l3Pane) { p.log = path })
}

func l3Attach(c *core) *l3Pane {
	log := portstest.NewCallLog()
	pane := &l3Pane{FakeHerdrPort: portstest.NewFakeHerdrPort(log)}
	hosts := portstest.NewFakeHostRuntime(log)
	fence := ports.HostFence{HostID: "local", Generation: 1}
	hosts.SetFence("local", fence)
	hosts.SetConnected(fence, "test", true)
	c.rt.HerdrPort, c.rt.HostRuntime = pane, hosts
	c.rt.RunPaneReader, c.rt.StyledPaneReader = l3Reader{pane}, l3Reader{pane}
	return pane
}

func l3Exec(t *testing.T, c *core, stmt string, args ...any) {
	t.Helper()
	ctx := context.Background()
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func l3Rows(t *testing.T, c *core, query string, args ...any) []string {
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

func l3DDL(t *testing.T, c *core, stmt string) {
	t.Helper()
	file := l3Rows(t, c, "SELECT file FROM pragma_database_list WHERE name='main'")[0]
	raw, err := sql.Open("sqlite", "file:"+file+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

func l3Until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never happened: " + what)
		}
	}
}
