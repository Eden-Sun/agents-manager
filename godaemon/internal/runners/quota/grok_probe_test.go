package quota

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/probews"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const grokTestSocket = "/run/herdr/m4p.sock"

const grokUsageScreen = "Weekly limit (SuperGrok)\n  ████░░  14%\n  Resets: September 12, 2027 16:28"

type fakeProbeHerdr struct {
	mu        sync.Mutex
	startErrs []error
	starts    int
	creates   []string
	closed    []string
	sent      []string
	screen    string
	pane      *herdr.PaneInfo
}

func (f *fakeProbeHerdr) WorkspaceCreate(cwd, label string, env any) (herdr.WorkspaceInfo, herdr.PaneInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates = append(f.creates, cwd+"|"+label)
	return herdr.WorkspaceInfo{WorkspaceID: "w1"}, herdr.PaneInfo{PaneID: "w1:p1", WorkspaceID: "w1"}, nil
}

func (f *fakeProbeHerdr) WorkspaceClose(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, id)
	return nil
}

func (f *fakeProbeHerdr) AgentStart(name, kind, paneID string, _ []string, _ uint64) (herdr.AgentInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	if len(f.startErrs) > 0 {
		err := f.startErrs[0]
		f.startErrs = f.startErrs[1:]
		return herdr.AgentInfo{}, err
	}
	return herdr.AgentInfo{PaneID: paneID}, nil
}

func (f *fakeProbeHerdr) PaneGet(string) (*herdr.PaneInfo, error) { return f.pane, nil }

func (f *fakeProbeHerdr) PaneSendText(_, text string) error {
	f.sent = append(f.sent, text)
	return nil
}

func (f *fakeProbeHerdr) PaneSendKeys(_ string, keys []string) error {
	f.sent = append(f.sent, strings.Join(keys, "+"))
	return nil
}

func (f *fakeProbeHerdr) PaneRead(string, string, uint32) (herdr.PaneRead, error) {
	return herdr.PaneRead{Text: f.screen}, nil
}

type fakeGrokStore struct {
	got   []qm.Quota
	fence *qm.Fence
}

func (s *fakeGrokStore) SetFenced(host, base string, q qm.Quota, f *qm.Fence) error {
	s.got = append(s.got, q)
	s.fence = f
	return nil
}

type toolsMap map[string]tools.HostTools

func (m toolsMap) Snapshot(h string) (tools.HostTools, bool) { v, ok := m[h]; return v, ok }

func busy() error {
	return &herdr.HerdrError{Code: "agent_pane_busy", Message: "not an available shell"}
}

func grokTools(loggedIn *bool) toolsMap {
	path := "/usr/bin/grok"
	off := 0
	return toolsMap{"m4p": {Tools: map[string]tools.ToolInfo{"grok": {Installed: true, Path: &path, LoggedIn: loggedIn}}, UTCOffsetSecs: &off}}
}

func grokFixture(t *testing.T) (*GrokDeps, *fakeProbeHerdr, *fakeGrokStore, *bool) {
	t.Helper()
	yes := true
	idle := herdr.StatusIdle
	grok := "grok"
	h := &fakeProbeHerdr{screen: grokUsageScreen, pane: &herdr.PaneInfo{Agent: &grok, AgentStatus: &idle}}
	store := &fakeGrokStore{}
	now := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	loggedOut := new(bool)
	d := &GrokDeps{
		Disabled: func(context.Context, string) bool { return false },
		Fence: func(_ context.Context, h string) (*ports.HostFence, error) {
			return &ports.HostFence{HostID: ports.HostID(h), Generation: 7}, nil
		},
		IsCurrent:     func(context.Context, ports.HostFence) bool { return true },
		Home:          func(context.Context, ports.HostFence) (string, error) { return "/home/remote-grok", nil },
		Tools:         grokTools(&yes),
		Detect:        func(context.Context, string) error { t.Error("already detected"); return nil },
		MarkLoggedOut: func(string) { *loggedOut = true },
		Client: func(context.Context, ports.HostFence) (ProbeClient, error) {
			return ProbeClient{Herdr: h, Socket: grokTestSocket}, nil
		},
		Label:   func(context.Context, string) string { return GrokProbeLabel },
		Probes:  probews.New(portstest.NewFakeClock(0), portstest.NewFakeLocalFS(nil)),
		Store:   store,
		Locks:   NewHostProbeLocks(),
		Backoff: NewBackoff(time.Now),
		Sleep: func(_ context.Context, d time.Duration) error {
			now = now.Add(d)
			return nil
		},
		Now:     func() time.Time { return now },
		NewName: func() string { return "amquotatest" },
	}
	return d, h, store, loggedOut
}

func TestAgentStartWaitsForTheNewPanesShellInsteadOfFailingTheProbe(t *testing.T) {
	d, h, _, _ := grokFixture(t)
	h.startErrs = []error{busy(), busy()}
	if _, err := d.StartWhenShellReady(context.Background(), h, "n", "w1:p1"); err != nil || h.starts != 3 {
		t.Fatalf("busy twice, then the shell is ready: %v starts=%d", err, h.starts)
	}
	h.starts = 0
	for range ShellReadyAttempts {
		h.startErrs = append(h.startErrs, busy())
	}
	_, err := d.StartWhenShellReady(context.Background(), h, "n2", "w1:p1")
	if !PaneBusy(err) || h.starts != ShellReadyAttempts {
		t.Fatalf("有上限：一直 busy 就照實回錯: %v starts=%d", err, h.starts)
	}
	h.starts, h.startErrs = 0, []error{&herdr.HerdrError{Code: "invalid_agent_argument"}}
	if _, err := d.StartWhenShellReady(context.Background(), h, "n3", "w1:p1"); err == nil || h.starts != 1 {
		t.Fatalf("other errors are not retried: %v starts=%d", err, h.starts)
	}
}

func TestAgentStartKeepsThePreviousTwelveAttemptShellReadyWindow(t *testing.T) {
	d, h, _, _ := grokFixture(t)
	for range 10 {
		h.startErrs = append(h.startErrs, busy())
	}
	if _, err := d.StartWhenShellReady(context.Background(), h, "late", "w1:p1"); err != nil || h.starts != 11 {
		t.Fatalf("ten busy then success: %v starts=%d", err, h.starts)
	}
}

func TestBackoffParksExpiresAndForgetsOnlyThatHost(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	b := NewBackoff(func() time.Time { return now })
	b.Park("local-grok", time.Minute)
	if !b.CoolingDown("local-grok") {
		t.Fatal("parked")
	}
	now = now.Add(2 * time.Minute)
	if b.CoolingDown("local-grok") {
		t.Fatal("an expired park clears itself")
	}
	long := 10 * time.Minute
	b.Park("mac-builder/grok", long)
	b.Park("other/grok", long)
	b.Park("grok", long)
	b.ForgetHost("mac-builder")
	if b.CoolingDown("mac-builder/grok") || !b.CoolingDown("other/grok") || !b.CoolingDown("grok") {
		t.Fatal("只清那台")
	}
	b.Park("mac-builder/grok", long)
	b.ForgetHost("ma")
	if !b.CoolingDown("mac-builder/grok") {
		t.Fatal("前綴相同但不是同一台不能誤清")
	}
	b.ForgetHost(qm.LocalHost)
	if b.CoolingDown("grok") || !b.CoolingDown("mac-builder/grok") {
		t.Fatal("local forget clears only bare keys")
	}
}

func TestADroppedAgentNameIsNotAFailedProbe(t *testing.T) {
	if !NameLost(&herdr.HerdrError{Code: "agent_name_not_found"}) || NameLost(&herdr.HerdrError{Code: "pane_not_found"}) || NameLost(errors.New("socket closed")) {
		t.Fatal("NameLost")
	}
}

func TestTheProbePaneIsReadyOnceGrokIsUpOnIt(t *testing.T) {
	pane := func(agent string, st herdr.AgentStatus) *herdr.PaneInfo {
		p := &herdr.PaneInfo{}
		if agent != "" {
			p.Agent = &agent
		}
		if st != "" {
			p.AgentStatus = &st
		}
		return p
	}
	if !GrokPaneReady(pane("grok", herdr.StatusIdle)) || !GrokPaneReady(pane("grok", herdr.StatusBlocked)) || !GrokPaneReady(pane("grok", herdr.StatusWorking)) {
		t.Fatal("ready states")
	}
	if GrokPaneReady(pane("", "")) || GrokPaneReady(pane("grok", herdr.StatusUnknown)) || GrokPaneReady(pane("claude", herdr.StatusIdle)) || GrokPaneReady(nil) {
		t.Fatal("not ready")
	}
}

func TestAGrokProbePublishesFencedAndClosesItsWorkspace(t *testing.T) {
	d, h, store, _ := grokFixture(t)
	ok, err := d.RefreshGrok(context.Background(), "m4p")
	if err != nil || !ok {
		t.Fatalf("probe: %v %v", ok, err)
	}
	if len(store.got) != 1 || store.got[0].SevenDay.UsedPct != 14 || *store.got[0].SevenDay.ResetsAt != "2027-09-12T16:28:00.000Z" {
		t.Fatalf("published %+v", store.got)
	}
	if store.fence == nil || store.fence.Host != "m4p" || store.fence.Generation != 7 {
		t.Fatalf("fence %+v", store.fence)
	}
	if len(h.creates) != 1 || h.creates[0] != "/home/remote-grok|am-quota-grok" {
		t.Fatalf("workspace uses the host HOME: %v", h.creates)
	}
	if strings.Join(h.sent, ",") != "/usage,Enter" {
		t.Fatalf("keys %v", h.sent)
	}
	if len(h.closed) != 1 || len(d.Probes.Leftovers(grokTestSocket)) != 0 || d.Probes.IsOurs("/run/herdr/other.sock", h.closed[0]) {
		t.Fatalf("workspace closed and deregistered: %v", h.closed)
	}
}

func TestAnUnreadableRemoteHomeSkipsTheGrokProbe(t *testing.T) {
	d, h, store, _ := grokFixture(t)
	d.Home = func(context.Context, ports.HostFence) (string, error) {
		return "", errors.New("injected remote HOME read failure")
	}
	_, err := d.RefreshGrok(context.Background(), "m4p")
	if err == nil || !strings.Contains(err.Error(), "HOME") {
		t.Fatalf("retain the HOME failure reason: %v", err)
	}
	if len(h.creates) != 0 || len(store.got) != 0 {
		t.Fatal("no workspace and no quota")
	}
	d.Home = func(context.Context, ports.HostFence) (string, error) { return "/home/remote-grok", nil }
	if ok, err := d.RefreshGrok(context.Background(), "m4p"); err != nil || !ok || len(h.creates) != 1 {
		t.Fatalf("the next poll retries naturally: %v %v", ok, err)
	}
}

func TestALoginScreenMarksTheHostLoggedOutAndOtherFailuresPark(t *testing.T) {
	d, h, store, loggedOut := grokFixture(t)
	h.screen = "Sign in to Grok\nApprove in your browser"
	got, err := d.RefreshGrokIfDue(context.Background(), "m4p")
	if err != nil || got != nil || !*loggedOut || len(store.got) != 0 || d.Backoff.CoolingDown("m4p/grok") {
		t.Fatalf("login screen: %v %v loggedOut=%v", got, err, *loggedOut)
	}
	if len(h.closed) != 1 {
		t.Fatal("the workspace is closed on the error path too")
	}
	h.screen = "Loading…"
	if _, err := d.RefreshGrokIfDue(context.Background(), "m4p"); err == nil || !d.Backoff.CoolingDown("m4p/grok") {
		t.Fatalf("a probe that never renders parks the host: %v", err)
	}
	if got, err := d.RefreshGrokIfDue(context.Background(), "m4p"); got != nil || err != nil {
		t.Fatal("cooling down: skipped")
	}
}

func TestGrokIsNotProbedWhenDisabledMissingOrNotLoggedIn(t *testing.T) {
	d, h, _, _ := grokFixture(t)
	d.Disabled = func(context.Context, string) bool { return true }
	if got, _ := d.RefreshGrokIfDue(context.Background(), "m4p"); got != nil || len(h.creates) != 0 {
		t.Fatal("disabled")
	}
	d, h, _, _ = grokFixture(t)
	d.Tools = grokTools(nil)
	if got, _ := d.RefreshGrokIfDue(context.Background(), "m4p"); got != nil {
		t.Fatal("unknown login")
	}
	d.Tools = toolsMap{"m4p": {Tools: map[string]tools.ToolInfo{}}}
	if ok, err := d.RefreshGrok(context.Background(), "m4p"); ok || err != nil {
		t.Fatal("not installed = Ok(false)")
	}
	if len(h.creates) != 0 {
		t.Fatal("no probe")
	}
}

func TestGrokProbeNameTakesTheULIDTail(t *testing.T) {
	if got := GrokProbeName("01ARZ3NDEKTSV4RRFFQ69G5FAV"); got != "amquota9g5fav" {
		t.Fatalf("name %q", got)
	}
}
