package hostshell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/panelive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const session = "agents-manager"

type fakeHosts struct {
	mu      sync.Mutex
	down    bool
	session string
	home    string
}

func (h *fakeHosts) ClientFor(_ context.Context, host string) (ports.HostFence, ports.SessionID, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		return ports.HostFence{}, "", &ports.LcError{Kind: ports.LcUpstream, Message: "host `" + host + "` is not connected"}
	}
	return ports.HostFence{HostID: host, Generation: 1}, ports.SessionID(h.session), nil
}

func (h *fakeHosts) SessionForHost(context.Context, string) (ports.SessionID, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return ports.SessionID(h.session), true
}

func (h *fakeHosts) Home(context.Context, string) (string, error) { return h.home, nil }

type paneHosts struct{ h *fakeHosts }

func (p paneHosts) ClientFor(ctx context.Context, host string) (ports.HostFence, ports.SessionID, error) {
	return p.h.ClientFor(ctx, host)
}

func (p paneHosts) SessionForHost(ctx context.Context, host string) string {
	s, _ := p.h.SessionForHost(ctx, host)
	return string(s)
}

type fakeHerdr struct {
	*portstest.FakeHerdrPort
	mu     sync.Mutex
	shells map[string]ports.HerdrPaneShell
}

func (f *fakeHerdr) PaneShell(ctx context.Context, fence ports.HostFence, sess ports.SessionID, paneID string) (ports.HerdrPaneShell, error) {
	if _, err := f.FakeHerdrPort.PaneShell(ctx, fence, sess, paneID); err != nil {
		return ports.HerdrPaneShell{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shells[paneID], nil
}

func (f *fakeHerdr) WorkspaceCreate(ctx context.Context, fence ports.HostFence, sess ports.SessionID, cwd, label string, env map[string]string) (ports.HerdrWorkspaceInfo, ports.HerdrPaneInfo, error) {
	w, p, err := f.FakeHerdrPort.WorkspaceCreate(ctx, fence, sess, cwd, label, env)
	if err != nil {
		return w, p, err
	}
	p.TabID = w.ID + ":t1"
	f.SetPane(p)
	return w, p, nil
}

func (f *fakeHerdr) setShellPID(paneID string, pid int64) {
	f.mu.Lock()
	f.shells[paneID] = ports.HerdrPaneShell{ShellPID: &pid}
	f.mu.Unlock()
}

func (f *fakeHerdr) calls(method string) int {
	n := 0
	for _, c := range f.CallsSnapshot() {
		if c.Method == method {
			n++
		}
	}
	return n
}

type fakeProbe struct {
	mu     sync.Mutex
	dump   string
	listen map[int32][]uint16
}

func tree(procs ...[3]any) string {
	var b strings.Builder
	for _, p := range procs {
		fmt.Fprintf(&b, "%d %d 1024 %s\n", p[0], p[1], p[2])
	}
	b.WriteString("---AM-ENV---\n")
	return b.String()
}

func (p *fakeProbe) set(dump string, listen map[int32][]uint16) {
	p.mu.Lock()
	p.dump, p.listen = dump, listen
	p.mu.Unlock()
}

func (p *fakeProbe) Dump(context.Context, ports.HostID) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dump, nil
}

func (p *fakeProbe) ShellTree(ctx context.Context, host ports.HostID, _ int32) (string, error) {
	return p.Dump(ctx, host)
}

func (p *fakeProbe) ListenPorts(_ context.Context, _ ports.HostID, pids []int32) ([]uint16, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []uint16{}
	for _, pid := range pids {
		out = append(out, p.listen[pid]...)
	}
	return out, true, nil
}

type fakeHints struct {
	mu    sync.Mutex
	panes map[string]ports.BotID
}

func (h *fakeHints) ForHost(context.Context, ports.HostID) (map[string]ports.BotID, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]ports.BotID{}
	for k, v := range h.panes {
		out[k] = v
	}
	return out, nil
}

type fakeSide struct {
	mu     sync.Mutex
	drafts []string
	logins []string
	wakes  []string
}

func (s *fakeSide) ClearShellDraft(_ context.Context, host, pane string) {
	s.mu.Lock()
	s.drafts = append(s.drafts, host+"/"+pane)
	s.mu.Unlock()
}

func (s *fakeSide) ForgetLogin(host, pane string) {
	s.mu.Lock()
	s.logins = append(s.logins, host+"/"+pane)
	s.mu.Unlock()
}

func (s *fakeSide) WakeStream(host, pane string) {
	s.mu.Lock()
	s.wakes = append(s.wakes, host+"/"+pane)
	s.mu.Unlock()
}

func (s *fakeSide) AnnounceIfChanged(context.Context, string) {}
func (s *fakeSide) ForgetLive(string, string)                 {}

type noEvents struct{}

func (noEvents) Emit(context.Context, string, any) error { return nil }

type env struct {
	t     *testing.T
	ctx   context.Context
	store *db.CoreStore
	hosts *fakeHosts
	herdr *fakeHerdr
	probe *fakeProbe
	hints *fakeHints
	side  *fakeSide
	svc   *Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	t.Parallel()
	store, _ := testdb.ShadowStore(t, "")
	e := &env{
		t: t, ctx: context.Background(), store: store,
		hosts: &fakeHosts{session: session, home: "/home/me"},
		herdr: &fakeHerdr{FakeHerdrPort: portstest.NewFakeHerdrPort(nil), shells: map[string]ports.HerdrPaneShell{}},
		probe: &fakeProbe{}, hints: &fakeHints{panes: map[string]ports.BotID{}}, side: &fakeSide{},
	}
	panes, err := reconcile.NewPanes(reconcile.PaneDeps{Store: store, Hosts: paneHosts{e.hosts}, Herdr: e.herdr, Probe: e.probe, Side: e.side, Events: noEvents{}})
	if err != nil {
		t.Fatal(err)
	}
	e.svc, err = New(Deps{Store: store, Hosts: e.hosts, Herdr: e.herdr, Probe: e.probe, Hints: e.hints, Tracked: panes, Side: e.side})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(e.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(e.ctx, stmt, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) count(stmt string, args ...any) int64 {
	e.t.Helper()
	var n int64
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(e.ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(&n); err != nil {
				return err
			}
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
	return n
}

func (e *env) newPane(label string) ports.HerdrPaneInfo {
	e.t.Helper()
	_, p, err := e.herdr.WorkspaceCreate(e.ctx, ports.HostFence{HostID: "local", Generation: 1}, session, "/tmp", label, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) reg(p ports.HerdrPaneInfo) Shell {
	return Shell{Host: "local", HerdrSession: session, WorkspaceID: p.WorkspaceID, TabID: p.TabID, PaneID: p.ID, CWD: "/tmp", CreatedAt: db.Now()}
}

func (e *env) only(s Shell) {
	e.svc.mu.Lock()
	e.svc.shells = []Shell{s}
	e.svc.mu.Unlock()
	e.clearLive()
}

func (e *env) clearLive() {
	e.svc.deps.Live.Clear()
}

func (e *env) registry() []Shell { return e.svc.forHost("local") }

func (e *env) tracked(paneID, workspace, tab, kind string, listen any) {
	now := db.Now()
	e.exec("INSERT INTO panes (pane_id, host, workspace_id, tab_id, cwd, kind, listen_ports, last_output_at, first_seen, last_seen) VALUES (?, 'local', ?, ?, '/tmp/proj', ?, ?, ?, ?, ?)",
		paneID, workspace, tab, kind, listen, now, now, now)
}

func (e *env) giveToBot(paneID string) {
	now := db.Now()
	e.exec("INSERT OR IGNORE INTO projects (id,path,label,host,created_at) VALUES ('pb','/tmp/pb','pb','local',?)", now)
	e.exec("INSERT OR IGNORE INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('bb','pb','bb','claude','t',?)", now)
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES (?, 'bb','running','idle',?,?)", "run-"+paneID, paneID, now)
}

func (e *env) setAgent(p ports.HerdrPaneInfo, name string) {
	p.Agent = &name
	e.herdr.SetPane(p)
}

func (e *env) typeableShell(pid int64) ports.HerdrPaneInfo {
	p := e.newPane("shell")
	e.only(e.reg(p))
	e.herdr.setShellPID(p.ID, pid)
	e.probe.set(tree([3]any{pid, 1, "-zsh"}), nil)
	return p
}

func code(err error) string {
	if err == nil {
		return "ok"
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return "other"
	}
	if lc.Kind == ports.LcForbidden {
		s, _ := lc.Body["error"].(string)
		return s
	}
	if lc.Kind == ports.LcConflict {
		s, _ := lc.Body["reason"].(string)
		return s
	}
	if s, ok := map[ports.LcErrorKind]string{ports.LcNotFound: "404", ports.LcUpstream: "upstream", ports.LcBad: "400"}[lc.Kind]; ok {
		return s
	}
	return "other"
}

func (e *env) access(paneID string, a Access) string {
	_, err := e.svc.Registered(e.ctx, "local", paneID, a)
	return code(err)
}

func TestConcurrentOpensCannotExceedThePerHostLimit(t *testing.T) {
	e := newEnv(t)
	for n := 0; n < MaxPerHost-1; n++ {
		e.svc.Register(Shell{Host: "local", HerdrSession: session, WorkspaceID: fmt.Sprintf("ws-%d", n), TabID: fmt.Sprintf("ws-%d:t1", n), PaneID: fmt.Sprintf("ws-%d:p1", n), CWD: "/tmp", CreatedAt: db.Now()})
	}
	cwd := "/tmp"
	second := make(chan error, 1)
	var once sync.Once
	e.svc.deps.afterQuotaCheck = func(string) {
		once.Do(func() {
			go func() {
				_, err := e.svc.Open(e.ctx, "local", &cwd)
				second <- err
			}()
			time.Sleep(50 * time.Millisecond)
		})
	}
	_, first := e.svc.Open(e.ctx, "local", &cwd)
	var other error
	select {
	case other = <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting open should finish after the first releases its slot")
	}
	if (first == nil) == (other == nil) {
		t.Fatalf("only the final available slot may be opened: %v / %v", first, other)
	}
	if code(first) != "too_many_shells" && code(other) != "too_many_shells" {
		t.Fatalf("the losing open must report the host shell cap: %v / %v", first, other)
	}
	if got := len(e.registry()); got != MaxPerHost {
		t.Fatalf("registry holds %d shells", got)
	}
}

func TestOpenUsesAProjectWorkspaceOrTheHostHome(t *testing.T) {
	e := newEnv(t)
	sh, err := e.svc.Open(e.ctx, "local", nil)
	if err != nil || sh.CWD != "/home/me" || sh.HerdrSession != session {
		t.Fatalf("no project falls back to $HOME: %+v %v", sh, err)
	}
	if e.herdr.calls("workspace.create") != 1 || e.herdr.calls("tab.create") != 0 {
		t.Fatal("a host without a live workspace gets a fresh shell workspace")
	}
	e.exec("INSERT INTO projects (id,path,label,host,workspace_id,created_at) VALUES ('p1','/srv/app','p','local','ws-1',?)", db.Now())
	blank := "   "
	sh, err = e.svc.Open(e.ctx, "local", &blank)
	if err != nil || sh.CWD != "/srv/app" || sh.WorkspaceID != "ws-1" {
		t.Fatalf("a blank cwd defaults to the host's project: %+v %v", sh, err)
	}
	if e.herdr.calls("tab.create") != 1 {
		t.Fatal("a live project workspace gets a new tab")
	}
	e.hosts.down = true
	if _, err := e.svc.Open(e.ctx, "local", nil); code(err) != "upstream" {
		t.Fatalf("a down host fails before a pane is registered: %v", err)
	}
	if len(e.registry()) != 2 {
		t.Fatal("a failed open must not register")
	}
}

func TestAShellIsOnlyRecognisedOnTheHostItWasOpenedOn(t *testing.T) {
	e := newEnv(t)
	e.svc.Register(Shell{Host: "local", HerdrSession: session, WorkspaceID: "w1", TabID: "w1:t2", PaneID: "w1:p2", CWD: "/tmp"})
	e.svc.Register(Shell{Host: "mac_builder", HerdrSession: session, WorkspaceID: "w3", TabID: "w3:t1", PaneID: "w3:p1", CWD: "/Users/me"})
	for _, c := range []struct {
		host, pane string
		want       bool
	}{{"local", "w1:p2", true}, {"mac_builder", "w3:p1", true}, {"mac_builder", "w1:p2", false}, {"local", "w1:p1", false}} {
		if _, ok := e.svc.find(c.host, c.pane); ok != c.want {
			t.Errorf("%s/%s recognised=%v", c.host, c.pane, ok)
		}
	}
}

func TestATrackedPaneIsReachableThroughThePaneTable(t *testing.T) {
	e := newEnv(t)
	e.tracked("w1:pS", "w1", "w1:t1", "shell", nil)
	got, err := e.svc.Registered(e.ctx, "local", "w1:pS", View)
	if err != nil || got.CWD != "/tmp/proj" || got.WorkspaceID != "w1" {
		t.Fatalf("a tracked pane must be viewable: %+v %v", got, err)
	}
	if e.access("w1:pX", View) != "404" {
		t.Fatal("an unknown pane is not found")
	}
	if _, err := e.svc.Registered(e.ctx, "mac_builder", "w1:pS", View); code(err) != "404" {
		t.Fatal("the same pane id on another host is not found")
	}
}

func TestTypingIsRefusedWhenThePaneCannotBeChecked(t *testing.T) {
	e := newEnv(t)
	e.tracked("w1:pS", "w1", "w1:t1", "shell", nil)
	e.hosts.down = true
	_, err := e.svc.Registered(e.ctx, "local", "w1:pS", Type)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "pane_state_unknown" || lc.Body["retryable"] != true {
		t.Fatalf("an unreadable pane must not be typeable: %v", err)
	}
	if e.access("w1:pS", View) != "ok" {
		t.Fatal("viewing needs no live check")
	}
}

func TestARemoteServicePaneIsReadOnlyButALocalOneWithoutPortsIsNot(t *testing.T) {
	v := func(l LiveVerdict) *LiveVerdict { return &l }
	for _, c := range []struct {
		live   *LiveVerdict
		local  bool
		kind   string
		listen []uint16
		want   string
	}{
		{v(Typeable), false, "service", nil, "read_only_pane"},
		{v(Typeable), false, "shell", []uint16{8080}, "read_only_pane"},
		{v(Typeable), false, "shell", nil, "ok"},
		{v(Typeable), true, "service", nil, "ok"},
		{nil, false, "shell", nil, "pane_state_unknown"},
		{nil, true, "shell", nil, "pane_state_unknown"},
		{v(ReadOnly), true, "shell", nil, "read_only_pane"},
		{v(Agent), true, "shell", nil, "agent_pane"},
		{v(Gone), true, "shell", nil, "404"},
	} {
		if got := code(TypingDecision(c.live, c.local, c.kind, c.listen)); got != c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
	err := readOnlyError([]uint16{3010, 8080})
	if err.Body["message"] != "這顆 pane 在 listen 3010, 8080，只能看不能打字（送 Ctrl-C 就是把它關掉）" {
		t.Fatalf("message: %v", err.Body["message"])
	}
	if got, ok := readOnlyError(nil).Body["listen_ports"].([]uint16); !ok || got == nil {
		t.Fatal("listen_ports must serialise as an array")
	}
}

func TestAPaneWithALiveRunIsNeverTypeableEvenIfItGotRecordedAsAShell(t *testing.T) {
	e := newEnv(t)
	e.giveToBot("w1:pA")
	e.tracked("w1:pA", "w1", "w1:t1", "shell", nil)
	for _, a := range []Access{View, Type} {
		if got := e.access("w1:pA", a); got != "agent_pane" {
			t.Errorf("access %d: %s", a, got)
		}
	}
}

func TestAnAgentTheUserStartedInTheirOwnShellStaysTypeableButABotsPaneDoesNot(t *testing.T) {
	e := newEnv(t)
	var panes []ports.HerdrPaneInfo
	e.probe.set(tree([3]any{41101, 1, "-zsh"}), nil)
	for i := 0; i < 3; i++ {
		p := e.newPane("shell")
		e.herdr.setShellPID(p.ID, 41101)
		e.setAgent(p, "agy")
		e.svc.Register(e.reg(p))
		panes = append(panes, p)
	}
	mine := panes[0]
	if err := e.svc.SendText(e.ctx, "local", mine.ID, "4/0AX-code", true); err != nil {
		t.Fatalf("a user-run agent in their own shell is typeable: %v", err)
	}
	if err := e.svc.SendKeys(e.ctx, "local", mine.ID, []string{"down", "enter"}); err != nil {
		t.Fatalf("keys too: %v", err)
	}
	if e.herdr.calls("pane.send_text") != 1 || e.herdr.calls("pane.send_keys") != 2 {
		t.Fatal("text, its enter and the keys must reach herdr")
	}
	if len(e.side.wakes) != 2 {
		t.Fatalf("each send wakes the stream: %v", e.side.wakes)
	}
	e.giveToBot(panes[1].ID)
	if err := e.svc.SendText(e.ctx, "local", panes[1].ID, "nope", false); code(err) != "agent_pane" {
		t.Fatalf("run on pane: %v", err)
	}
	e.hints.panes[panes[2].ID] = "hb"
	if err := e.svc.SendKeys(e.ctx, "local", panes[2].ID, []string{"enter"}); code(err) != "agent_pane" {
		t.Fatalf("spawn hint: %v", err)
	}
}

func TestTypingRechecksThePaneLive(t *testing.T) {
	e := newEnv(t)
	e.probe.set(tree([3]any{41001, 1, "-zsh"}, [3]any{41002, 41001, "sleep 60"}, [3]any{41003, 1, "-zsh"}, [3]any{41004, 41003, "node dev-server"}),
		map[int32][]uint16{41004: {3010}})
	vim := e.newPane("vim")
	e.herdr.setShellPID(vim.ID, 41001)
	e.tracked(vim.ID, vim.WorkspaceID, vim.TabID, "service", "3010")
	if got := e.access(vim.ID, Type); got != "ok" {
		t.Fatalf("a stale stored port must not block a local pane: %s", got)
	}
	dev := e.newPane("dev")
	e.herdr.setShellPID(dev.ID, 41003)
	e.tracked(dev.ID, dev.WorkspaceID, dev.TabID, "service", nil)
	if got := e.access(dev.ID, Type); got != "read_only_pane" {
		t.Fatalf("a listening pane is read-only: %s", got)
	}
	e.tracked("ws-9:pGone", "ws-9", "ws-9:t1", "service", nil)
	if got := e.access("ws-9:pGone", Type); got != "404" {
		t.Fatalf("a pane herdr no longer has is gone: %s", got)
	}
	e.setAgent(vim, "kid")
	e.giveToBot(vim.ID)
	e.clearLive()
	if got := e.access(vim.ID, Type); got != "agent_pane" {
		t.Fatalf("an agent now in the pane: %s", got)
	}
}

func TestADaemonOpenedShellIsRecheckedLiveBeforeTyping(t *testing.T) {
	e := newEnv(t)
	p := e.newPane("shell")
	e.herdr.setShellPID(p.ID, 41101)
	e.probe.set(tree([3]any{41101, 1, "-zsh"}), nil)
	reg := func(tab, sess string) Shell {
		s := e.reg(p)
		s.TabID, s.HerdrSession = tab, sess
		return s
	}
	e.only(reg(p.TabID, session))
	if got := e.access(p.ID, Type); got != "ok" {
		t.Fatal(got)
	}
	e.only(reg("some-other-tab", session))
	if got := e.access(p.ID, Type); got != "404" {
		t.Fatalf("a reused id is not the same pane: %s", got)
	}
	e.only(reg(p.TabID, "some-old-session"))
	if got := e.access(p.ID, Type); got != "404" {
		t.Fatalf("another session: %s", got)
	}
	e.only(reg(p.TabID, session))
	e.setAgent(p, "kid")
	e.giveToBot(p.ID)
	e.clearLive()
	if got := e.access(p.ID, Type); got != "agent_pane" {
		t.Fatal(got)
	}
	if got := e.access(p.ID, View); got != "ok" {
		t.Fatal(got)
	}
	gone := reg(p.TabID, session)
	gone.PaneID = "ws-404:pGone"
	e.only(gone)
	if got := e.access("ws-404:pGone", Type); got != "404" {
		t.Fatal(got)
	}
}

func TestACachedTypeableVerdictDoesNotAuthorizeAfterAnAgentAppears(t *testing.T) {
	e := newEnv(t)
	p := e.typeableShell(41101)
	if got := e.access(p.ID, Type); got != "ok" {
		t.Fatal(got)
	}
	e.setAgent(p, "kid")
	e.giveToBot(p.ID)
	if err := e.svc.SendText(e.ctx, "local", p.ID, "must not reach the agent", false); code(err) != "agent_pane" {
		t.Fatalf("agent appeared after the first check: %v", err)
	}
	if e.herdr.calls("pane.send_text") != 0 {
		t.Fatal("nothing may be sent after the pane state changes")
	}
}

func TestACachedTypeableVerdictDoesNotAuthorizeAReusedPaneID(t *testing.T) {
	e := newEnv(t)
	p := e.typeableShell(41101)
	if got := e.access(p.ID, Type); got != "ok" {
		t.Fatal(got)
	}
	p.TabID = "another-tab"
	e.herdr.SetPane(p)
	if err := e.svc.SendKeys(e.ctx, "local", p.ID, []string{"ctrl+c"}); code(err) != "404" {
		t.Fatalf("the same id in another tab is not our shell: %v", err)
	}
	if e.herdr.calls("pane.send_keys") != 0 {
		t.Fatal("nothing may be sent to the reused id")
	}
}

func TestACachedTypeableVerdictDoesNotAuthorizeAfterThePaneStartsListening(t *testing.T) {
	e := newEnv(t)
	p := e.typeableShell(41101)
	if got := e.access(p.ID, Type); got != "ok" {
		t.Fatal(got)
	}
	e.probe.set(tree([3]any{41101, 1, "-zsh"}), map[int32][]uint16{41101: {3010}})
	if err := e.svc.SendKeys(e.ctx, "local", p.ID, []string{"ctrl+c"}); code(err) != "read_only_pane" {
		t.Fatalf("a new listener makes typing read-only: %v", err)
	}
	if e.herdr.calls("pane.send_keys") != 0 {
		t.Fatal("nothing may be sent after a listener appears")
	}
}

func TestAReadOnlyVerdictIsReusedForThreeSecondsOnly(t *testing.T) {
	e := newEnv(t)
	now := time.Unix(1_800_000_000, 0)
	e.svc.deps.Now = func() time.Time { return now }
	p := e.typeableShell(41101)
	e.probe.set(tree([3]any{41101, 1, "-zsh"}), map[int32][]uint16{41101: {3010}})
	if got := e.access(p.ID, Type); got != "read_only_pane" {
		t.Fatal(got)
	}
	e.probe.set(tree([3]any{41101, 1, "-zsh"}), nil)
	now = now.Add(panelive.TTL - time.Millisecond)
	if got := e.access(p.ID, Type); got != "read_only_pane" {
		t.Fatalf("a read-only verdict is reused inside the window: %s", got)
	}
	now = now.Add(time.Millisecond)
	if got := e.access(p.ID, Type); got != "ok" {
		t.Fatalf("the verdict expires after the window: %s", got)
	}
	e.probe.set(tree([3]any{41101, 1, "-zsh"}), map[int32][]uint16{41101: {3010}})
	if got := e.access(p.ID, Type); got != "read_only_pane" {
		t.Fatalf("a typeable verdict is never cached: %s", got)
	}
	e.svc.ForgetLive("local", p.ID)
	e.probe.set(tree([3]any{41101, 1, "-zsh"}), nil)
	if got := e.access(p.ID, Type); got != "ok" {
		t.Fatalf("forgetting drops the cached verdict: %s", got)
	}
}

func TestAnAgentCLIListeningInALoginShellIsTypeableButADevServerIsNot(t *testing.T) {
	e := newEnv(t)
	p := e.newPane("shell")
	e.only(e.reg(p))
	e.herdr.setShellPID(p.ID, 43101)
	agentTree := func(argv string) string { return tree([3]any{43101, 1, "-zsh"}, [3]any{43102, 43101, argv}) }
	for _, agent := range []string{"/home/u/.local/bin/agy", "claude --resume", "node /usr/lib/node_modules/@openai/codex/bin/codex.js", "grok"} {
		e.probe.set(agentTree(agent), map[int32][]uint16{43102: {39039, 38261}})
		if got := e.access(p.ID, Type); got != "ok" {
			t.Errorf("%s listening in a login shell must stay typeable: %s", agent, got)
		}
	}
	for _, dev := range []string{"node next dev --port 3010", "python3 -m http.server 8000", "/usr/bin/node server.js"} {
		e.clearLive()
		e.probe.set(agentTree(dev), map[int32][]uint16{43102: {3010}})
		if got := e.access(p.ID, Type); got != "read_only_pane" {
			t.Errorf("%s stays read-only: %s", dev, got)
		}
	}
	e.clearLive()
	e.probe.set(tree([3]any{43101, 1, "-zsh"}, [3]any{43102, 43101, "agy"}, [3]any{43103, 43101, "node vite"}), map[int32][]uint16{43102: {39039}, 43103: {5173}})
	if got := e.access(p.ID, Type); got != "read_only_pane" {
		t.Fatal(got)
	}
}

func TestTextAndKeyNamesAreBoundedBeforeTheyReachHerdr(t *testing.T) {
	if CheckText(strings.Repeat("a", MaxTextBytes)) != nil || CheckText("") != nil {
		t.Fatal("text at the limit and empty text are fine")
	}
	if code(CheckText(strings.Repeat("a", MaxTextBytes+1))) != "400" {
		t.Fatal("text over the limit is a 400")
	}
	ok := func(k ...string) bool { return CheckKeys(k) == nil }
	if !ok("ctrl+c") || !ok("enter") || !ok("y") || !ok("shift+tab", "up", "up") || !ok("/") {
		t.Fatal("ordinary key names pass")
	}
	many := make([]string, MaxKeys+1)
	for i := range many {
		many[i] = "a"
	}
	if ok() || ok("ctrl+c\nrm -rf ~") || ok("ctrl c") || ok("a\x00") || ok(strings.Repeat("x", 33)) || ok(many...) {
		t.Fatal("empty, whitespace, control characters, long names and floods are refused")
	}
	if !ok(many[:MaxKeys]...) {
		t.Fatal("the key limit itself is allowed")
	}
	e := newEnv(t)
	p := e.typeableShell(41101)
	if err := e.svc.SendKeys(e.ctx, "local", p.ID, nil); code(err) != "400" {
		t.Fatalf("the service checks keys itself: %v", err)
	}
	if err := e.svc.SendText(e.ctx, "local", p.ID, strings.Repeat("a", MaxTextBytes+1), true); code(err) != "400" {
		t.Fatalf("the service checks text itself: %v", err)
	}
	if e.herdr.calls("pane.get") != 0 {
		t.Fatal("bounds are checked before herdr is asked anything")
	}
}

func (e *env) trackedAfterRestart(label string) ports.HerdrPaneInfo {
	e.t.Helper()
	if len(e.registry()) != 0 {
		e.t.Fatal("the memory registry must be empty, as after a restart")
	}
	p := e.newPane(label)
	now := db.Now()
	e.exec("INSERT INTO panes (pane_id, host, workspace_id, tab_id, kind, last_output_at, first_seen, last_seen) VALUES (?, 'local', ?, ?, 'shell', ?, ?, ?)",
		p.ID, p.WorkspaceID, p.TabID, now, now, now)
	return p
}

func (e *env) open(paneID string) bool {
	p, err := e.herdr.PaneGet(e.ctx, ports.HostFence{}, session, paneID)
	if err != nil {
		e.t.Fatal(err)
	}
	return p != nil
}

func conflictBody(t *testing.T, err error) map[string]any {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		t.Fatalf("an unconfirmed close must be refused: %v", err)
	}
	return lc.Body
}

func TestEndingAnUnconfirmedServicePaneAfterARestartIsRefused(t *testing.T) {
	e := newEnv(t)
	dev := e.trackedAfterRestart("dev")
	e.probe.set(tree([3]any{42001, 1, "-zsh"}), map[int32][]uint16{42001: {8123}})
	e.herdr.setShellPID(dev.ID, 42001)
	body := conflictBody(t, e.svc.CloseConfirmed(e.ctx, "local", dev.ID, false))
	pane, _ := body["pane"].(map[string]any)
	if body["reason"] != "service_pane" || body["unverified"] != false || pane["kind"] != "service" || pane["read_only"] != true {
		t.Fatalf("body: %v", body)
	}
	if got, _ := pane["listen_ports"].([]uint16); len(got) != 1 || got[0] != 8123 {
		t.Fatalf("listen_ports: %v", pane["listen_ports"])
	}
	if !e.open(dev.ID) {
		t.Fatal("the pane must still be open")
	}
}

func TestEndingAnUnconfirmedPaneWhoseStateCannotBeReadIsRefused(t *testing.T) {
	e := newEnv(t)
	p := e.trackedAfterRestart("shell")
	body := conflictBody(t, e.svc.CloseConfirmed(e.ctx, "local", p.ID, false))
	if body["reason"] != "service_pane" || body["unverified"] != true {
		t.Fatalf("body: %v", body)
	}
	if !e.open(p.ID) {
		t.Fatal("the pane must still be open")
	}
	conflictBody(t, e.svc.Close(e.ctx, "local", p.ID))
}

func TestEndingAConfirmedShellAfterARestartClosesIt(t *testing.T) {
	e := newEnv(t)
	p := e.trackedAfterRestart("shell")
	if err := e.svc.CloseConfirmed(e.ctx, "local", p.ID, true); err != nil {
		t.Fatalf("a confirmed close goes through: %v", err)
	}
	if e.open(p.ID) {
		t.Fatal("herdr must have closed the pane")
	}
	if err := e.svc.CloseConfirmed(e.ctx, "local", p.ID, true); code(err) != "404" {
		t.Fatalf("a pane in neither whitelist is not found: %v", err)
	}
	cwd := "/tmp"
	opened, err := e.svc.Open(e.ctx, "local", &cwd)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Close(e.ctx, "local", opened.PaneID); err != nil {
		t.Fatalf("a shell this daemon opened closes without confirmation: %v", err)
	}
	if e.open(opened.PaneID) || len(e.registry()) != 0 {
		t.Fatal("the pane and its registration must be gone")
	}
	if len(e.side.logins) != 1 || e.side.logins[0] != "local/"+opened.PaneID {
		t.Fatalf("login assist state is forgotten on close: %v", e.side.logins)
	}
}

func TestACloseRefusalKeepsARegisteredHostShellAndDraft(t *testing.T) {
	e := newEnv(t)
	cwd := "/tmp"
	shell, err := e.svc.Open(e.ctx, "local", &cwd)
	if err != nil {
		t.Fatal(err)
	}
	now := db.Now()
	e.exec("INSERT INTO panes (pane_id, host, workspace_id, tab_id, kind, last_output_at, first_seen, last_seen) VALUES (?, 'local', ?, ?, 'shell', ?, ?, ?)",
		shell.PaneID, shell.WorkspaceID, shell.TabID, now, now, now)
	e.herdr.EnqueueErr("pane.close", errors.New("herdr refused"))
	err = e.svc.CloseConfirmed(e.ctx, "local", shell.PaneID, true)
	if code(err) != "upstream" {
		t.Fatalf("a herdr refusal must reach the caller: %v", err)
	}
	if !e.open(shell.PaneID) || len(e.registry()) != 1 {
		t.Fatal("the memory registry must retain the live shell")
	}
	if e.count("SELECT COUNT(*) FROM panes WHERE host='local' AND pane_id=?", shell.PaneID) != 1 {
		t.Fatal("pane metadata remains available")
	}
	if len(e.side.drafts) != 0 || len(e.side.logins) != 0 {
		t.Fatal("a refused close clears nothing")
	}
	if err := e.svc.CloseConfirmed(e.ctx, "local", shell.PaneID, true); err != nil {
		t.Fatalf("the retry closes it: %v", err)
	}
	if e.open(shell.PaneID) || len(e.registry()) != 0 {
		t.Fatal("the pane and its registration must be gone")
	}
}

func TestAReusedPaneIDIsNotListedAsOurShell(t *testing.T) {
	e := newEnv(t)
	p := e.newPane("shell")
	e.only(e.reg(p))
	if list, err := e.svc.List(e.ctx, "local"); err != nil || len(list) != 1 {
		t.Fatalf("the same pane is listed: %v %v", list, err)
	}
	other := e.reg(p)
	other.TabID = "some-other-tab"
	e.only(other)
	if list, err := e.svc.List(e.ctx, "local"); err != nil || len(list) != 0 {
		t.Fatalf("someone else's pane is not our shell: %v %v", list, err)
	}
	if len(e.registry()) != 0 {
		t.Fatal("a dead registration is swept")
	}
	if len(e.side.drafts) != 1 || e.side.drafts[0] != "local/"+p.ID {
		t.Fatalf("the swept shell's draft is cleared: %v", e.side.drafts)
	}
	e.only(e.reg(p))
	e.herdr.EnqueueErr("pane.get", errors.New("herdr is away"))
	if list, _ := e.svc.List(e.ctx, "local"); len(list) != 1 {
		t.Fatal("an unreadable pane stays listed")
	}
}

func TestAReusedPaneIDIsNotReadAsOurShellTerminal(t *testing.T) {
	e := newEnv(t)
	p := e.newPane("shell")
	e.only(e.reg(p))
	e.herdr.SetScreen(p.ID, "private output from the new pane")
	p.TabID = "another-tab"
	e.herdr.SetPane(p)
	if _, err := e.svc.Read(e.ctx, "local", p.ID, "recent", 20, false); code(err) != "404" {
		t.Fatalf("a reused id is no longer our shell: %v", err)
	}
	if e.herdr.calls("pane.read") != 0 {
		t.Fatal("the new pane's output must not be read")
	}
}

func TestClosingARegisteredShellWhoseIDWasReusedDoesNotCloseTheNewPane(t *testing.T) {
	e := newEnv(t)
	p := e.newPane("shell")
	stale := e.reg(p)
	stale.TabID = "some-other-tab"
	e.only(stale)
	if err := e.svc.CloseConfirmed(e.ctx, "local", p.ID, false); code(err) != "404" {
		t.Fatalf("the pane table has no such pane: %v", err)
	}
	if !e.open(p.ID) {
		t.Fatal("someone else's pane must not be closed")
	}
	if len(e.registry()) != 0 {
		t.Fatal("a registration that is no longer ours is dropped")
	}
}

func TestClosingARegisteredShellThatNowRunsABotAgentIsRefused(t *testing.T) {
	e := newEnv(t)
	cwd := "/tmp"
	shell, err := e.svc.Open(e.ctx, "local", &cwd)
	if err != nil {
		t.Fatal(err)
	}
	e.setAgent(ports.HerdrPaneInfo{ID: shell.PaneID, WorkspaceID: shell.WorkspaceID, TabID: shell.TabID}, "kid")
	e.giveToBot(shell.PaneID)
	if err := e.svc.CloseConfirmed(e.ctx, "local", shell.PaneID, true); code(err) != "agent_pane" {
		t.Fatalf("a pane running a bot's agent must not be closed: %v", err)
	}
	if !e.open(shell.PaneID) || len(e.registry()) != 1 {
		t.Fatal("the pane and its registration stay")
	}
}

func TestAListeningPaneCanBeWatchedButNeverTypedInto(t *testing.T) {
	for _, kind := range []string{"shell", "service"} {
		if !Allowed(kind, false, View) || !Allowed(kind, false, Type) || !Allowed(kind, true, View) || Allowed(kind, true, Type) {
			t.Errorf("%s", kind)
		}
	}
	for _, kind := range []string{"agent", "", "anything"} {
		for _, ro := range []bool{false, true} {
			if Allowed(kind, ro, View) || Allowed(kind, ro, Type) {
				t.Errorf("%s", kind)
			}
		}
	}
}

func TestTheTerminalShapeIsUnchangedForTextAndMarkedForANSI(t *testing.T) {
	e := newEnv(t)
	p := e.newPane("shell")
	e.only(e.reg(p))
	e.herdr.EnqueueScreen(p.ID, ports.HerdrPaneRead{Text: "plain screen", Source: "visible", Revision: 7, Truncated: true})
	text, err := e.svc.Read(e.ctx, "local", p.ID, "visible", 200, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := text["format"]; has || text["text"] != "plain screen" || text["revision"] != uint64(7) || text["truncated"] != true || text["cwd"] != "/tmp" {
		t.Fatalf("text shape: %v", text)
	}
	if text["columns"] != nil || text["rows"] != nil {
		t.Fatalf("unknown geometry is null: %v", text)
	}
	ansi, err := e.svc.Read(e.ctx, "local", p.ID, "visible", 200, true)
	if err != nil || ansi["format"] != "ansi" || len(ansi) != len(text)+1 {
		t.Fatalf("ansi shape: %v %v", ansi, err)
	}
	if _, err := e.svc.Read(e.ctx, "local", p.ID, "everything", 200, false); code(err) != "400" {
		t.Fatalf("an unknown source is a 400: %v", err)
	}
	e.hosts.mu.Lock()
	e.hosts.session = "another-session"
	e.hosts.mu.Unlock()
	if _, err := e.svc.Read(e.ctx, "local", p.ID, "visible", 200, false); code(err) != "404" {
		t.Fatalf("a shell from another herdr session is not found: %v", err)
	}
}

func TestAnEchoAfterASendCarriesTheANSISnapshot(t *testing.T) {
	e := newEnv(t)
	p := e.newPane("shell")
	e.only(e.reg(p))
	echoed, err := e.svc.EchoTerminal(e.ctx, "local", p.ID)
	if err != nil || echoed["format"] != "ansi" || echoed["pane_id"] != p.ID {
		t.Fatalf("echo: %v %v", echoed, err)
	}
	last := e.herdr.CallsSnapshot()
	var read *portstest.RecordedHerdrCall
	for i := range last {
		if last[i].Method == "pane.read_ansi" {
			read = &last[i]
		}
	}
	if read == nil || read.Source != ports.PaneReadVisible || read.Lines != echoLines {
		t.Fatalf("the echo reads %d visible ansi lines: %+v", echoLines, read)
	}
}

func TestAFailedEchoReadIsAnError(t *testing.T) {
	e := newEnv(t)
	p := e.newPane("shell")
	e.only(e.reg(p))
	e.herdr.EnqueueErr("pane.read_ansi", errors.New("read failed"))
	if _, err := e.svc.EchoTerminal(e.ctx, "local", p.ID); code(err) != "upstream" {
		t.Fatalf("the route turns this into terminal:null: %v", err)
	}
}

func TestShellSourceMatchesTheRustModuleVerbatim(t *testing.T) {
	collapse := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return collapse(string(b))
	}
	shell := read("../../../../daemon/src/shell.rs")
	for _, s := range []string{
		`"` + sqlTrackedPane + `"`,
		`pub const MAX_PER_HOST: usize = 8;`,
		`pub const MAX_TEXT_BYTES: usize = 256 * 1024;`,
		`pub const MAX_KEYS: usize = 64;`,
		`const MAX_KEY_LEN: usize = 32;`,
		`const SHELL_LABEL: &str = "shell";`,
		`const LIVE_TTL: std::time::Duration = std::time::Duration::from_secs(3);`,
		`const ECHO_LINES: u32 = 200;`,
		`"` + msgReadOnly + `"`,
		`"這顆 pane 在 listen {list}，只能看不能打字（送 Ctrl-C 就是把它關掉）"`,
		`"` + msgStateUnknown + `"`,
		`"` + msgAgentPane + `"`,
		`LcError::conflict("too_many_shells", json!({"host": host, "max": MAX_PER_HOST}))`,
		`["visible", "recent", "recent_unwrapped", "detection"]`,
		`"text is too long ({} bytes, max {MAX_TEXT_BYTES})"`,
		`"too many keys ({}, max {MAX_KEYS})"`,
	} {
		if !strings.Contains(shell, collapse(s)) {
			t.Errorf("shell.rs drifted: %s", s)
		}
	}
	base := read("../../../../crates/am-base/src/db.rs")
	if want := `"SELECT * FROM projects WHERE deleted_at IS NULL ORDER BY position, created_at"`; !strings.Contains(base, want) ||
		sqlLiveProjects != strings.Replace(strings.Trim(want, `"`), "*", "host, path, workspace_id", 1) {
		t.Errorf("live_projects drifted: %s", sqlLiveProjects)
	}
}
