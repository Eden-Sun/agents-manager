package runwire

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrport"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type l25Authority struct {
	*hostauth.Manager
	gate sync.RWMutex
}

func (a *l25Authority) RunIfCurrent(ctx context.Context, f ports.HostFence, fn func(context.Context) error) (bool, error) {
	a.gate.RLock()
	defer a.gate.RUnlock()
	return true, fn(ports.WithHeldFence(ctx, f))
}

func TestL25HerdrAtWithinDoesNotRetakeFenceWithWriterWaiting(t *testing.T) {
	e := newEnv(t)
	path := filepath.Join(t.TempDir(), "h.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	received := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		line, err := bufio.NewReader(c).ReadBytes('\n')
		if err != nil {
			return
		}
		var req struct {
			ID     string `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(line, &req) != nil {
			return
		}
		received <- req.Method
		reply, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"agent": map[string]any{"name": "b", "agent": "claude", "agent_status": "idle", "workspace_id": "w", "tab_id": "t", "pane_id": "p"}}})
		_, _ = c.Write(append(reply, '\n'))
	}()
	a := &l25Authority{Manager: e.auth}
	e.b.Auth = a
	rt := *e.b.RT
	rt.Mode = ports.ModeLive
	c := herdr.NewClient(path)
	rt.HerdrPort = &herdrport.Port{Authority: a, Routes: l26Routes{"s": c}}
	e.b.RT = &rt
	fence := e.localFence()
	client, ok := e.b.HerdrAt(e.ctx, "local", "s", &fence)
	if !ok {
		t.Fatal("HerdrAt refused current client")
	}
	inside := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := a.RunIfCurrent(context.Background(), fence, func(ctx context.Context) error {
			close(inside)
			<-release
			_, err := client.(start.ContextBound).Within(ctx).AgentStart("b", "claude", "p", nil, 1000)
			return err
		})
		done <- err
	}()
	<-inside
	writer := make(chan struct{})
	go func() { a.gate.Lock(); close(writer); a.gate.Unlock() }()
	deadline := time.Now().Add(5 * time.Second)
	for a.gate.TryRLock() {
		a.gate.RUnlock()
		if time.Now().After(deadline) {
			t.Fatal("writer did not wait")
		}
		runtime.Gosched()
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent.start deadlocked")
	}
	<-writer
	select {
	case got := <-received:
		if got != "agent.start" {
			t.Fatal(got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent.start missing")
	}
}

type l25Preflight struct{ start.Preflight }

func (l25Preflight) KindInstalled(context.Context, string, string) error       { return nil }
func (l25Preflight) ClaudeHookWarning(context.Context, db.Bot, string) *string { return nil }
func (l25Preflight) Pretrust(context.Context, db.Bot, string, string) []string { return nil }
func (l25Preflight) LaunchRev(db.Bot) string                                   { return "" }

type l25Forks struct{}

func (l25Forks) ForkFrom(context.Context, ports.BotID) (*string, error) { return nil, nil }

type l25Launcher struct{}

func (l25Launcher) Prepare(context.Context, start.LaunchRequest) (start.LaunchPlan, error) {
	return start.LaunchPlan{Agent: "test", Env: map[string]any{}}, nil
}

type l25Flags struct{}

func (l25Flags) StartFlags(context.Context) (start.StartFlags, error) { return start.StartFlags{}, nil }

type l25OpenPort struct {
	ports.HerdrPort
	after func()
}

func (p l25OpenPort) WorkspaceCreate(ctx context.Context, f ports.HostFence, s ports.SessionID, cwd, label string, env map[string]string) (ports.HerdrWorkspaceInfo, ports.HerdrPaneInfo, error) {
	w, pane, err := p.HerdrPort.WorkspaceCreate(ctx, f, s, cwd, label, env)
	if err == nil && p.after != nil {
		p.after()
	}
	return w, pane, err
}

type l25Wire struct {
	mu     sync.Mutex
	calls  []string
	closed string
}

func (s *l25Wire) client(t *testing.T) *herdr.Client {
	path := filepath.Join(t.TempDir(), "h.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.handle(c)
		}
	}()
	return herdr.NewClient(path)
}
func (s *l25Wire) handle(c net.Conn) {
	defer c.Close()
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return
	}
	var req struct {
		ID     string `json:"id"`
		Method string `json:"method"`
		Params struct {
			PaneID string `json:"pane_id"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &req) != nil {
		return
	}
	s.mu.Lock()
	s.calls = append(s.calls, req.Method)
	if req.Method == "pane.close" {
		s.closed = req.Params.PaneID
	}
	s.mu.Unlock()
	ans := map[string]any{"id": req.ID}
	switch req.Method {
	case "workspace.create":
		ans["result"] = map[string]any{"workspace": map[string]any{"workspace_id": "w"}, "root_pane": map[string]any{"pane_id": "p1", "workspace_id": "w", "tab_id": "t"}}
	case "agent.start":
		ans["error"] = map[string]string{"code": "failure", "message": "failed"}
	case "pane.close":
		ans["result"] = map[string]any{"ok": true}
	case "tab.list":
		ans["result"] = map[string]any{"tabs": []any{}}
	default:
		ans["error"] = map[string]string{"code": "unexpected", "message": req.Method}
	}
	out, _ := json.Marshal(ans)
	_, _ = c.Write(append(out, '\n'))
}
func (s *l25Wire) methods() []string  { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.calls) }
func (s *l25Wire) closedPane() string { s.mu.Lock(); defer s.mu.Unlock(); return s.closed }
func l25Start(t *testing.T, supersede bool) (*env, *l25Wire, error) {
	t.Helper()
	e := newEnv(t)
	e.auth.Apply([]hosts.HostCfg{{Name: "rem", SSH: "rem", HerdrSession: "s"}})
	fence, err := e.auth.CurrentFence(e.ctx, "rem")
	if err != nil || fence == nil {
		t.Fatal(err)
	}
	e.host.HostRuntime.SetFence("rem", *fence)
	e.host.HostRuntime.SetConnected(*fence, "s", true)
	if _, err = e.raw.Exec("UPDATE projects SET host='rem' WHERE id='p'; UPDATE runs SET state='exited' WHERE id='r'"); err != nil {
		t.Fatal(err)
	}
	r := build(t, e)
	e.b.Peers.StartForkSources = func() start.ForkSources { return l25Forks{} }
	e.b.Peers.StartPreflight = func() start.Preflight { return l25Preflight{} }
	e.b.Peers.StartLauncher = func() start.Launcher { return l25Launcher{} }
	e.b.Peers.StartFlags = func() start.Flags { return l25Flags{} }
	e.b.Peers.StartHerdr = e.b.HerdrAt
	wire := &l25Wire{}
	rt := *e.b.RT
	rt.Mode = ports.ModeLive
	var after func()
	if supersede {
		after = func() { e.auth.Reconnect("rem") }
	}
	rt.HerdrPort = l25OpenPort{HerdrPort: &herdrport.Port{Authority: e.auth, Routes: l26Routes{"s": wire.client(t)}}, after: after}
	e.b.RT = &rt
	_, err = r.Start.RestartStart(e.ctx, "b", ports.StartOpts{}, fence)
	return e, wire, err
}
func TestL25SupersededAfterPaneReplyDoesNotSendCleanupOrStart(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	e, wire, err := l25Start(t, true)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Body["reason"] != "host_superseded" {
		t.Fatalf("err=%v", err)
	}
	calls := wire.methods()
	if !slices.Equal(calls, []string{"workspace.create"}) {
		t.Fatalf("calls=%v", calls)
	}
	if !strings.Contains(logs.String(), `level=WARN msg="could not close the pane" pane_id=p1`) || strings.Count(logs.String(), "could not close the pane") != 1 {
		t.Fatalf("logs=%s", logs.String())
	}
	if e.scalar("SELECT count(*) FROM runs WHERE bot_id='b' AND state IN ('starting','running')") != "0" {
		t.Fatal("run remains active")
	}
}
func TestL25AgentStartFailureClosesOpenedPane(t *testing.T) {
	e, wire, err := l25Start(t, false)
	if err == nil {
		t.Fatal("expected failure")
	}
	calls := wire.methods()
	if !slices.Contains(calls, "agent.start") || !slices.Contains(calls, "pane.close") || wire.closedPane() != "p1" {
		t.Fatalf("calls=%v", calls)
	}
	if e.scalar("SELECT count(*) FROM runs WHERE bot_id='b' AND state IN ('starting','running')") != "0" {
		t.Fatal("run remains active")
	}
}
