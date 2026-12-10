package preview

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var lctx = context.Background()

type fakeHerdr struct {
	mu       sync.Mutex
	calls    []string
	panes    map[string]*ports.HerdrPaneInfo
	tabs     map[string]uint32
	sendErr  error
	getErr   error
	shellPID *int64
	nextPane int
}

func newFakeHerdr() *fakeHerdr {
	return &fakeHerdr{panes: map[string]*ports.HerdrPaneInfo{}, tabs: map[string]uint32{}}
}

func (h *fakeHerdr) log(f ports.HostFence, s ports.SessionID, what string, args ...string) {
	h.calls = append(h.calls, fmt.Sprintf("%s@%d/%s %s %s", f.HostID, f.Generation, s, what, strings.Join(args, ",")))
}

func (h *fakeHerdr) PaneGet(_ context.Context, f ports.HostFence, s ports.SessionID, id string) (*ports.HerdrPaneInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log(f, s, "get", id)
	if h.getErr != nil {
		return nil, h.getErr
	}
	return h.panes[id], nil
}

func (h *fakeHerdr) PaneRead(_ context.Context, f ports.HostFence, s ports.SessionID, id string, src ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log(f, s, "read", id, string(src), fmt.Sprint(lines))
	if h.panes[id] == nil {
		return ports.HerdrPaneRead{}, errors.New("no pane")
	}
	return ports.HerdrPaneRead{Text: "tail of " + id}, nil
}

func (h *fakeHerdr) PaneShell(_ context.Context, f ports.HostFence, s ports.SessionID, id string) (ports.HerdrPaneShell, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log(f, s, "shell", id)
	return ports.HerdrPaneShell{ShellPID: h.shellPID}, nil
}

func (h *fakeHerdr) PaneSendText(_ context.Context, f ports.HostFence, s ports.SessionID, id, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log(f, s, "text", id, text)
	return h.sendErr
}

func (h *fakeHerdr) PaneSendKeys(_ context.Context, f ports.HostFence, s ports.SessionID, id string, keys []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log(f, s, "keys", id, strings.Join(keys, "+"))
	return nil
}

func (h *fakeHerdr) PaneClose(_ context.Context, f ports.HostFence, s ports.SessionID, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log(f, s, "close", id)
	if p := h.panes[id]; p != nil {
		h.tabs[p.TabID]--
		delete(h.panes, id)
	}
	return nil
}

func (h *fakeHerdr) PaneSplit(_ context.Context, f ports.HostFence, s ports.SessionID, target, dir, cwd string, _ map[string]string) (ports.HerdrPaneInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log(f, s, "split", target, dir, cwd)
	h.nextPane++
	p := &ports.HerdrPaneInfo{ID: fmt.Sprintf("p%d", h.nextPane), WorkspaceID: "w1", TabID: "t1"}
	h.panes[p.ID] = p
	h.tabs["t1"]++
	return *p, nil
}

func (h *fakeHerdr) TabList(_ context.Context, f ports.HostFence, s ports.SessionID, ws string) ([]ports.HerdrTabInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log(f, s, "tabs", ws)
	var out []ports.HerdrTabInfo
	for id, n := range h.tabs {
		out = append(out, ports.HerdrTabInfo{ID: id, WorkspaceID: ws, PaneCount: n})
	}
	return out, nil
}

func (h *fakeHerdr) TabClose(_ context.Context, f ports.HostFence, s ports.SessionID, tab string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log(f, s, "tabclose", tab)
	delete(h.tabs, tab)
	return true, nil
}

func (h *fakeHerdr) joined() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.calls, "\n")
}

func localEnv(h *fakeHerdr) LocalEnv {
	return LocalEnv{Herdr: h, Fence: ports.HostFence{HostID: "local", Generation: 4}, Session: "main", OwnPID: -1}
}

func TestLocalEnvSpawnSplitsTypesAndPressesEnterInTheRunSession(t *testing.T) {
	h := newFakeHerdr()
	id, err := localEnv(h).Spawn(lctx, "p0", "/repo/web", "bun run dev")
	if err != nil || id != "p1" {
		t.Fatalf("%q %v", id, err)
	}
	want := "local@4/main split p0,down,/repo/web\nlocal@4/main text p1,bun run dev\nlocal@4/main keys p1,enter"
	if h.joined() != want {
		t.Fatalf("calls:\n%s", h.joined())
	}
}

func TestLocalEnvSpawnClosesThePaneItMadeWhenTypingFails(t *testing.T) {
	h := newFakeHerdr()
	h.sendErr = errors.New("pane busy")
	if _, err := localEnv(h).Spawn(lctx, "p0", "/repo", "x"); err == nil {
		t.Fatal("typing failed")
	}
	if len(h.panes) != 0 || !strings.HasSuffix(h.joined(), "close p1") {
		t.Fatalf("the half-made pane must be closed:\n%s", h.joined())
	}
}

func TestLocalEnvPaneAliveTailAndClose(t *testing.T) {
	h := newFakeHerdr()
	e := localEnv(h)
	id, _ := e.Spawn(lctx, "p0", "/repo", "x")
	if a := e.PaneAlive(lctx, id); a == nil || !*a {
		t.Fatal("alive")
	}
	if a := e.PaneAlive(lctx, "gone"); a == nil || *a {
		t.Fatal("a pane herdr does not know is dead, not unknown")
	}
	if got := e.PaneTail(lctx, id); got != "tail of p1" || !strings.Contains(h.joined(), "read p1,recent,40") {
		t.Fatalf("%q\n%s", got, h.joined())
	}
	if e.PaneTail(lctx, "gone") != "" {
		t.Fatal("an unreadable pane has an empty tail")
	}
	if !e.ClosePane(lctx, id) || len(h.panes) != 0 {
		t.Fatal("close")
	}
	if _, left := h.tabs["t1"]; left {
		t.Fatalf("the emptied tab must be closed too:\n%s", h.joined())
	}
	if !e.ClosePane(lctx, "gone") {
		t.Fatal("closing a pane that is already gone succeeds")
	}
	h.getErr = errors.New("herdr down")
	if e.ClosePane(lctx, id) || e.PaneAlive(lctx, id) != nil {
		t.Fatal("when herdr cannot answer, close fails and alive is unknown")
	}
}

func TestLocalEnvPortProbesUseTheRealLoopback(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(l.Addr().(*net.TCPAddr).Port)
	e := localEnv(newFakeHerdr())
	if !e.PortListening(lctx, port) || e.PortReleased(lctx, port) {
		t.Fatal("a listening port is listening and not released")
	}
	if s := e.PortState(lctx, port); s == nil || !*s {
		t.Fatal("state")
	}
	_ = l.Close()
	if e.PortListening(lctx, port) {
		t.Fatal("closed")
	}
	if !e.PortReleased(lctx, port) {
		t.Fatal("a closed port can be bound again")
	}
}

type fakeProbe struct {
	dump, listen, cwds, cmds string
	ok                       bool
	asked                    [][]int32
}

func (p *fakeProbe) Dump(context.Context) (string, bool) { return p.dump, p.ok }
func (p *fakeProbe) Listen(_ context.Context, pids []int32) (string, bool) {
	p.asked = append(p.asked, pids)
	return p.listen, p.ok
}
func (p *fakeProbe) Cwds(_ context.Context, pids []int32) (string, bool) {
	p.asked = append(p.asked, pids)
	return p.cwds, p.ok
}
func (p *fakeProbe) Commands(context.Context) (string, bool) { return p.cmds, p.ok }

func TestLocalEnvScanServersJoinsTheThreeProbes(t *testing.T) {
	p := &fakeProbe{ok: true, cmds: "  77 node /repo/web/node_modules/.bin/vite\n", listen: "p77\nn127.0.0.1:5173\n", cwds: "p77\nn/repo/web\n"}
	e := localEnv(newFakeHerdr())
	e.Probe = p
	got, ok := e.ScanServers(lctx, []string{"/repo"})
	if !ok || len(got) != 1 || got[0].Port != 5173 || got[0].Cwd != "/repo/web" {
		t.Fatalf("%+v %v", got, ok)
	}
	if len(p.asked) != 2 || p.asked[0] != nil || len(p.asked[1]) != 1 || p.asked[1][0] != 77 {
		t.Fatalf("%v", p.asked)
	}
	p.listen = ""
	if got, ok := e.ScanServers(lctx, []string{"/repo"}); !ok || len(got) != 0 {
		t.Fatalf("nothing listening is an empty, known answer: %v %v", got, ok)
	}
	p.ok = false
	if _, ok := e.ScanServers(lctx, []string{"/repo"}); ok {
		t.Fatal("a failed probe is unknown")
	}
	e.Probe = nil
	if _, ok := e.ScanServers(lctx, nil); ok {
		t.Fatal("no probe is unknown")
	}
}

type scriptShell struct {
	out   map[string]string
	fail  map[string]bool
	asked []string
}

func (s *scriptShell) Run(_ context.Context, script string) (string, bool) {
	s.asked = append(s.asked, script)
	for k, v := range s.out {
		if strings.Contains(script, k) {
			return v, !s.fail[k]
		}
	}
	return "", false
}

func TestLocalEnvRepoKeyAsksGitThroughTheLocalShell(t *testing.T) {
	sh := &scriptShell{out: map[string]string{"rev-parse": "/repo/.git\n", "remote.origin.url": "git@x:y.git\n"}, fail: map[string]bool{}}
	e := localEnv(newFakeHerdr())
	e.Shell = sh
	k, ok := e.RepoKey(lctx, "/repo/it's")
	if !ok || k.Common != "/repo/.git" || !k.HasOrigin || k.Origin != "git@x:y.git" {
		t.Fatalf("%+v %v", k, ok)
	}
	if len(sh.asked) != 2 || !strings.Contains(sh.asked[0], `'/repo/it'\''s'`) {
		t.Fatalf("%q", sh.asked)
	}
	sh.fail["rev-parse"] = true
	if _, ok := e.RepoKey(lctx, "/repo"); ok {
		t.Fatal("not a repository")
	}
	e.Shell = nil
	if _, ok := e.RepoKey(lctx, "/repo"); ok {
		t.Fatal("no shell")
	}
}

func TestLocalEnvPaneListenersNeedsAShellPidAndAProbe(t *testing.T) {
	h := newFakeHerdr()
	e := localEnv(h)
	if _, ok := e.PaneListeners(lctx, "p1"); ok {
		t.Fatal("no probe")
	}
	e.Probe = &fakeProbe{ok: true}
	if _, ok := e.PaneListeners(lctx, "p1"); ok {
		t.Fatal("herdr gave no shell pid")
	}
	if !strings.Contains(h.joined(), "shell p1") {
		t.Fatalf("%s", h.joined())
	}
}
