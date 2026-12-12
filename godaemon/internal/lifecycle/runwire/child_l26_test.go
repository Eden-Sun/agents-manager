package runwire

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrport"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type l26Server struct {
	mu      sync.Mutex
	calls   []string
	agents  []map[string]any
	onPane  map[string]map[string]any
	listErr bool
}

func (s *l26Server) client(t *testing.T) *herdr.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "l26")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.handle(conn)
		}
	}()
	return herdr.NewClient(path)
}

func (s *l26Server) handle(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return
	}
	var req struct {
		ID     string `json:"id"`
		Method string `json:"method"`
		Params struct {
			Target string `json:"target"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &req) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, req.Method)
	answer := map[string]any{"id": req.ID}
	fail := func(code string) { answer["error"] = map[string]string{"code": code, "message": code} }
	switch req.Method {
	case "agent.get":
		if agent, ok := s.onPane[req.Params.Target]; ok {
			answer["result"] = map[string]any{"agent": agent}
		} else {
			fail("agent_not_found")
		}
	case "agent.list":
		if s.listErr {
			fail("internal")
		} else {
			answer["result"] = map[string]any{"agents": s.agents}
		}
	default:
		fail("unexpected")
	}
	raw, _ := json.Marshal(answer)
	conn.Write(append(raw, '\n'))
}

func (s *l26Server) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func l26Agent(pane, terminal, name, session string) map[string]any {
	a := map[string]any{"pane_id": pane, "workspace_id": "ws", "tab_id": "tab", "agent_status": "idle", "terminal_id": terminal, "name": name}
	if session != "" {
		a["agent_session"] = map[string]any{"kind": "id", "value": session}
	}
	return a
}

type l26Routes map[ports.SessionID]*herdr.Client

func (r l26Routes) HostClient(ports.HostID) (*herdr.Client, bool) { return r["s"], true }

func (r l26Routes) SessionClient(_ ports.HostID, session ports.SessionID) (*herdr.Client, bool) {
	c, ok := r[session]
	return c, ok
}

type l26Authority struct {
	*hostauth.Manager
	fenced func()
}

func (a *l26Authority) Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	f, err := a.Manager.Fence(ctx, host)
	if a.fenced != nil {
		a.fenced()
	}
	return f, err
}

type l26Rig struct {
	*env
	ops       ChildOps
	main, def *l26Server
	authority *l26Authority
}

func newL26(t *testing.T) *l26Rig {
	t.Helper()
	e := newEnv(t)
	rig := &l26Rig{env: e, main: &l26Server{}, def: &l26Server{}, authority: &l26Authority{Manager: e.auth}}
	e.auth.Apply([]hosts.HostCfg{{Name: "rem", SSH: "rem", HerdrSession: "s"}})
	rt := *e.b.RT
	rt.Mode = ports.ModeLive
	rt.HerdrPort = &herdrport.Port{Authority: e.auth, Routes: l26Routes{"s": rig.main.client(t), "default": rig.def.client(t)}}
	e.b.RT = &rt
	e.b.Auth = rig.authority
	e.b.Peers.StartHerdr = e.b.HerdrAt
	rig.ops = ChildOps{Run: &Run{Base: e.b}}
	return rig
}

func (r *l26Rig) exec(q string, args ...any) {
	r.t.Helper()
	if _, err := r.raw.Exec(q, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *l26Rig) client() start.HerdrClient {
	r.t.Helper()
	c, _, err := r.ops.ClientForRun(r.ctx, r.run())
	if err != nil {
		r.t.Fatal(err)
	}
	return c
}

func (r *l26Rig) onlyRead() {
	r.t.Helper()
	for _, m := range append(r.main.seen(), r.def.seen()...) {
		if m != "agent.get" && m != "agent.list" {
			r.t.Errorf("查目標時對 herdr 送了 %s", m)
		}
	}
}

func l26Refusal(t *testing.T, err error, kind ports.LcErrorKind) *ports.LcError {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != kind {
		t.Fatalf("err = %#v", err)
	}
	return lc
}

func l26Conflict(t *testing.T, err error, reason string, rest map[string]any) {
	t.Helper()
	want := map[string]any{"error": "conflict", "reason": reason}
	maps.Copy(want, rest)
	got := l26Refusal(t, err, ports.LcConflict).Body
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("body = %v, want %v", got, want)
	}
}

var l26Reused = map[string]any{"run_id": "r", "pane_id": "p1", "sent": false}

func l26Run(session string) func(*db.Run) {
	return func(run *db.Run) {
		pane, terminal, name := " p1 ", "term-1", "proj-alfa"
		run.PaneID, run.TerminalID, run.AgentName, run.NativeSessionID = &pane, &terminal, &name, &session
	}
}

func TestTheChildPaneIsOnlyUsedWhileItStillHoldsTheRunsAgent(t *testing.T) {
	const ours, theirs = "sess-ours", "sess-theirs"
	elsewhere := l26Agent("p9", "term-9", "other", ours)
	for _, tc := range []struct {
		name    string
		session string
		here    map[string]any
		list    []map[string]any
		listErr bool
		reused  bool
		calls   []string
	}{
		{"同一顆 agent 換了 session", ours, l26Agent("p1", "term-1", "proj-alfa", theirs), []map[string]any{elsewhere}, false, false, []string{"agent.get"}},
		{"別的終端帶著別的 session", ours, l26Agent("p1", "term-2", "proj-alfa", theirs), nil, false, true, []string{"agent.get"}},
		{"終端不同但 session 還是我們的", ours, l26Agent("p1", "term-2", "x", ours), []map[string]any{elsewhere}, false, false, []string{"agent.get"}},
		{"agent 搬到別的 pane", ours, nil, []map[string]any{elsewhere}, false, true, []string{"agent.get", "agent.list"}},
		{"沒有別的 pane 帶我們的 session", ours, nil, []map[string]any{l26Agent("p1", "term-1", "x", ours), l26Agent("p9", "term-9", "x", theirs)}, false, false, []string{"agent.get", "agent.list"}},
		{"run 沒記 session", " ", nil, []map[string]any{l26Agent("p9", "term-9", "x", "")}, false, false, []string{"agent.get"}},
		{"列不出 agent", ours, nil, []map[string]any{elsewhere}, true, false, []string{"agent.get", "agent.list"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newL26(t)
			if tc.here != nil {
				r.main.onPane = map[string]map[string]any{"p1": tc.here}
			}
			r.main.agents, r.main.listErr = tc.list, tc.listErr
			run := r.run()
			l26Run(tc.session)(&run)
			target, err := r.ops.ExecutionTarget(r.ctx, r.client(), run, db.Bot{})
			if tc.reused {
				l26Conflict(t, err, "pane_reused", l26Reused)
			} else if err != nil || target != "p1" {
				t.Fatalf("target = %q, err = %v", target, err)
			}
			if got := r.main.seen(); !slices.Equal(got, tc.calls) {
				t.Errorf("herdr 收到 %v，要 %v", got, tc.calls)
			}
			r.onlyRead()
		})
	}
}

func TestAChildRunWithoutAPaneHasNoTarget(t *testing.T) {
	r := newL26(t)
	blank := "  "
	for _, pane := range []*string{nil, new(string), &blank} {
		run := r.run()
		run.PaneID = pane
		_, err := r.ops.ExecutionTarget(r.ctx, r.client(), run, db.Bot{})
		if lc := l26Refusal(t, err, ports.LcNotFound); lc.Message != "pane" {
			t.Errorf("message = %q", lc.Message)
		}
	}
	if got := r.main.seen(); len(got) != 0 {
		t.Errorf("沒有 pane 還問了 herdr：%v", got)
	}
}

func TestAClientThatCannotListAgentsIsRefusedInsteadOfTrusted(t *testing.T) {
	r := newL26(t)
	foreign := struct{ start.HerdrClient }{r.client()}
	target, err := r.ops.ExecutionTarget(r.ctx, foreign, r.run(), db.Bot{})
	l26Refusal(t, err, ports.LcUpstream)
	if target != "" || len(r.main.seen()) != 0 {
		t.Errorf("target = %q, herdr 收到 %v", target, r.main.seen())
	}
}

func TestAHostThatChangesWhileTheChildClientIsResolvedIsARetryableConflict(t *testing.T) {
	changed := map[string]any{"run_id": "r", "retryable": true, "sent": false}
	for name, arm := range map[string]func(*l26Rig){
		"拿到 fence 後主機換代": func(r *l26Rig) { r.authority.fenced = func() { r.auth.Reconnect("rem") } },
		"拿到 fence 後專案換主機": func(r *l26Rig) {
			r.authority.fenced = func() { r.exec(`UPDATE projects SET host = 'local' WHERE id = 'p'`) }
		},
		"拿到 client 後主機換代": func(r *l26Rig) {
			r.b.Peers.StartHerdr = func(ctx context.Context, host string, session ports.SessionID, fence *ports.HostFence) (start.HerdrClient, bool) {
				c, ok := r.b.HerdrAt(ctx, host, session, fence)
				r.auth.Reconnect("rem")
				return c, ok
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newL26(t)
			r.exec(`UPDATE projects SET host = 'rem' WHERE id = 'p'`)
			if _, fence, err := r.ops.ClientForRun(r.ctx, r.run()); err != nil || fence.HostID != "rem" {
				t.Fatalf("前提：主機沒變時要拿得到 client：%v %v", fence, err)
			}
			arm(r)
			c, fence, err := r.ops.ClientForRun(r.ctx, r.run())
			l26Conflict(t, err, "host_changed", changed)
			if c != nil || fence != nil {
				t.Errorf("拒絕時還交出 client %v、fence %v", c, fence)
			}
			r.onlyRead()
		})
	}
}

func TestAChildRunOnAHostWithoutAFenceNamesTheRun(t *testing.T) {
	r := newL26(t)
	r.exec(`UPDATE projects SET host = 'nowhere' WHERE id = 'p'`)
	_, _, err := r.ops.ClientForRun(r.ctx, r.run())
	if lc := l26Refusal(t, err, ports.LcUpstream); !strings.Contains(lc.Message, "`r`") {
		t.Errorf("message = %q", lc.Message)
	}
}

func TestTheRunsOwnHerdrSessionWinsOverTheBots(t *testing.T) {
	r := newL26(t)
	r.exec(`UPDATE bots SET herdr_session = 'default' WHERE id = 'b'`)
	none := ""
	for _, tc := range []struct {
		session   *string
		main, def int
	}{{r.run().HerdrSession, 1, 0}, {&none, 1, 1}, {nil, 1, 2}} {
		run := r.run()
		run.HerdrSession = tc.session
		c, _, err := r.ops.ClientForRun(r.ctx, run)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.AgentGet("p1"); err != nil {
			t.Fatal(err)
		}
		if len(r.main.seen()) != tc.main || len(r.def.seen()) != tc.def {
			t.Errorf("run 的 session：%v 次，bot 的 session：%v 次；要 %d、%d", len(r.main.seen()), len(r.def.seen()), tc.main, tc.def)
		}
	}
}
