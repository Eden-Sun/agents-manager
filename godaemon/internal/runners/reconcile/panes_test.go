package reconcile

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type paneHosts struct{ err error }

func (h paneHosts) ClientFor(_ context.Context, host string) (ports.HostFence, ports.SessionID, error) {
	return ports.HostFence{HostID: host, Generation: 1}, "test", h.err
}

func (paneHosts) SessionForHost(context.Context, string) string { return "test" }

type shellHerdr struct {
	*portstest.FakeHerdrPort
	mu     sync.Mutex
	shells map[string]ports.HerdrPaneShell
}

func (s *shellHerdr) PaneShell(ctx context.Context, f ports.HostFence, sess ports.SessionID, paneID string) (ports.HerdrPaneShell, error) {
	if _, err := s.FakeHerdrPort.PaneShell(ctx, f, sess, paneID); err != nil {
		return ports.HerdrPaneShell{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shells[paneID], nil
}

type fakeProbe struct {
	dump    string
	dumpErr error
	ports   []uint16
}

func (p *fakeProbe) Dump(context.Context, ports.HostID) (string, error) { return p.dump, p.dumpErr }
func (p *fakeProbe) ListenPorts(context.Context, ports.HostID, []int32) ([]uint16, bool, error) {
	return p.ports, true, nil
}

type fakeSide struct {
	mu        sync.Mutex
	drafts    []string
	announced []string
	forgot    []string
}

func (s *fakeSide) ClearShellDraft(_ context.Context, host, pane string) {
	s.mu.Lock()
	s.drafts = append(s.drafts, host+"/"+pane)
	s.mu.Unlock()
}

func (s *fakeSide) AnnounceIfChanged(_ context.Context, host string) {
	s.mu.Lock()
	s.announced = append(s.announced, host)
	s.mu.Unlock()
}

func (s *fakeSide) ForgetLive(host, pane string) {
	s.mu.Lock()
	s.forgot = append(s.forgot, host+"/"+pane)
	s.mu.Unlock()
}

type paneEnv struct {
	*env
	p      *Panes
	herdr  *shellHerdr
	probe  *fakeProbe
	side   *fakeSide
	events *recorder
}

func newPaneEnv(t *testing.T) *paneEnv {
	t.Helper()
	e := newEnv(t)
	pe := &paneEnv{env: e, herdr: &shellHerdr{FakeHerdrPort: portstest.NewFakeHerdrPort(nil), shells: map[string]ports.HerdrPaneShell{}},
		probe: &fakeProbe{}, side: &fakeSide{}, events: newRecorder()}
	p, err := NewPanes(PaneDeps{Store: e.store, Hosts: paneHosts{}, Herdr: pe.herdr, Probe: pe.probe, Side: pe.side, Events: pe.events})
	if err != nil {
		t.Fatal(err)
	}
	pe.p = p
	return pe
}

func (pe *paneEnv) pane(id, kind string) {
	now := db.Now()
	pe.exec("INSERT INTO panes (pane_id, host, kind, last_output_at, first_seen, last_seen) VALUES (?, 'local', ?, ?, ?, ?)", id, kind, now, now, now)
	pe.herdr.SetPane(ports.HerdrPaneInfo{ID: id})
}

func (pe *paneEnv) count(stmt string, args ...any) int64 {
	pe.t.Helper()
	n, ok := pe.scalar(stmt, args...).(int64)
	if !ok {
		pe.t.Fatalf("not a count: %s", stmt)
	}
	return n
}

func (pe *paneEnv) rows(id string) int64 {
	return pe.count("SELECT COUNT(*) FROM panes WHERE host='local' AND pane_id=?", id)
}

func lcKind(t *testing.T, err error, kind ports.LcErrorKind) *ports.LcError {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != kind {
		t.Fatalf("want %s, got %v", kind, err)
	}
	return lc
}

func TestACloseThatHerdrRefusesKeepsTheRowAndReportsTheFailure(t *testing.T) {
	pe := newPaneEnv(t)
	pe.pane("w1:p1", "shell")
	pe.herdr.EnqueueErr("pane.close", errors.New("refused"))
	_, err := pe.p.CloseTracked(context.Background(), "local", "w1:p1", true)
	lcKind(t, err, ports.LcUpstream)
	if pe.rows("w1:p1") != 1 {
		t.Fatal("pane 還開著：紀錄保留")
	}
	ok, err := pe.p.CloseTracked(context.Background(), "local", "w1:p1", true)
	if err != nil || ok["closed"] != true || pe.rows("w1:p1") != 0 {
		t.Fatal(ok, err)
	}
	if !reflect.DeepEqual(pe.side.drafts, []string{"local/w1:p1"}) || !reflect.DeepEqual(pe.side.forgot, []string{"local/w1:p1"}) {
		t.Fatal("draft cleared and live state forgotten once")
	}
}

func TestFocusAsksHerdrForExactlyThatPane(t *testing.T) {
	pe := newPaneEnv(t)
	body, err := pe.p.Focus(context.Background(), "w1:p1", "local")
	if err != nil || !reflect.DeepEqual(body, map[string]any{"focused": true, "pane_id": "w1:p1"}) {
		t.Fatal(body, err)
	}
	var focus []string
	for _, c := range pe.herdr.CallsSnapshot() {
		if c.Method == "pane.focus" {
			focus = append(focus, c.PaneID+"@"+c.Fence.HostID)
		}
	}
	if !reflect.DeepEqual(focus, []string{"w1:p1@local"}) {
		t.Fatal(focus)
	}
}

func TestFocusingAPaneHerdrDoesNotKnowIsAnUpstreamError(t *testing.T) {
	pe := newPaneEnv(t)
	pe.herdr.EnqueueErr("pane.focus", errors.New("herdr error pane_not_found: w9:pNope"))
	_, err := pe.p.Focus(context.Background(), "w9:pNope", "local")
	if lc := lcKind(t, err, ports.LcUpstream); !strings.Contains(lc.Message, "pane_not_found") {
		t.Fatal(lc.Message)
	}
}

func TestAServicePaneNeedsConfirmationAndAnUnverifiedOneToo(t *testing.T) {
	pe := newPaneEnv(t)
	pe.pane("w1:p2", "shell")
	_, err := pe.p.CloseTracked(context.Background(), "local", "w1:p2", false)
	lc := lcKind(t, err, ports.LcConflict)
	if lc.Body["reason"] != "service_pane" || lc.Body["unverified"] != true || lc.Body["error"] != "conflict" {
		t.Fatal(lc.Body)
	}
	pid := int64(500)
	pe.herdr.shells["w1:p2"] = ports.HerdrPaneShell{ShellPID: &pid, ForegroundProcesses: []ports.HerdrProcessInfo{{PID: i64p(501), Argv: []string{"npm", "run", "dev"}}}}
	pe.probe.dump = "500 1 100 bash\n"
	pe.probe.ports = []uint16{5173}
	_, err = pe.p.CloseTracked(context.Background(), "local", "w1:p2", false)
	lc = lcKind(t, err, ports.LcConflict)
	pane := lc.Body["pane"].(map[string]any)
	if lc.Body["unverified"] != false || pane["kind"] != "service" || pane["read_only"] != true || *(pane["foreground"].(*string)) != "npm run dev" {
		t.Fatal(lc.Body)
	}
	if pe.rows("w1:p2") != 1 {
		t.Fatal("refused close keeps the row")
	}
	if _, err := pe.p.CloseTracked(context.Background(), "local", "w1:p2", true); err != nil || pe.rows("w1:p2") != 0 {
		t.Fatal(err)
	}
}

func TestAVerifiedPlainShellClosesWithoutConfirmation(t *testing.T) {
	pe := newPaneEnv(t)
	pe.pane("w1:p3", "service")
	pid := int64(500)
	pe.herdr.shells["w1:p3"] = ports.HerdrPaneShell{ShellPID: &pid}
	pe.probe.dump = "500 1 100 bash\n"
	out, err := pe.p.CloseTracked(context.Background(), "local", "w1:p3", false)
	if err != nil {
		t.Fatal(err)
	}
	if pane := out["pane"].(map[string]any); pane["kind"] != "shell" || pane["read_only"] != false {
		t.Fatal(pane)
	}
}

func TestAnAgentPaneIsNeverClosedHere(t *testing.T) {
	pe := newPaneEnv(t)
	pe.pane("pane-bot-01-a", "shell")
	b := pe.bot("a", "claude", "p-local")
	pe.run(b, "running", "idle")
	_, err := pe.p.CloseTracked(context.Background(), "local", "pane-"+b, true)
	if lc := lcKind(t, err, ports.LcForbidden); lc.Body["error"] != "agent_pane" {
		t.Fatal(lc.Body)
	}
	pe.pane("w1:agent", "shell")
	agent := "claude"
	pe.herdr.SetPane(ports.HerdrPaneInfo{ID: "w1:agent", Agent: &agent})
	_, err = pe.p.CloseTracked(context.Background(), "local", "w1:agent", true)
	lcKind(t, err, ports.LcForbidden)
	if pe.rows("w1:agent") != 1 {
		t.Fatal("kept")
	}
}

func TestAPaneHerdrNoLongerHasIsForgotten(t *testing.T) {
	pe := newPaneEnv(t)
	pe.pane("w1:gone", "shell")
	_, _ = pe.herdr.FakeHerdrPort.PaneGet(context.Background(), ports.HostFence{}, "", "w1:gone")
	if err := pe.herdr.PaneClose(context.Background(), ports.HostFence{}, "", "w1:gone"); err != nil {
		t.Fatal(err)
	}
	_, err := pe.p.CloseTracked(context.Background(), "local", "w1:gone", false)
	lcKind(t, err, ports.LcNotFound)
	if pe.rows("w1:gone") != 0 || len(pe.side.drafts) != 1 || len(pe.side.announced) != 1 {
		t.Fatal("row removed, draft cleared, change announced")
	}
	_, err = pe.p.CloseTracked(context.Background(), "local", "w1:never", false)
	lcKind(t, err, ports.LcNotFound)
}

func TestCloseClosesAnEmptyTabAfterThePane(t *testing.T) {
	pe := newPaneEnv(t)
	pe.pane("w1:p9", "shell")
	pe.herdr.SetPane(ports.HerdrPaneInfo{ID: "w1:p9", WorkspaceID: "w1", TabID: "w1:t9"})
	pe.exec("UPDATE panes SET workspace_id='w1', tab_id='w1:t9' WHERE pane_id='w1:p9'")
	if _, err := pe.p.CloseTracked(context.Background(), "local", "w1:p9", true); err != nil {
		t.Fatal(err)
	}
	var methods []string
	for _, c := range pe.herdr.CallsSnapshot() {
		methods = append(methods, c.Method)
	}
	if !strings.Contains(strings.Join(methods, ","), "pane.close,tab.list,pane.get") {
		t.Fatal(methods)
	}
}

func TestAdoptFillsOwnerAndPurposeButNeverOptsIntoGCSilently(t *testing.T) {
	pe := newPaneEnv(t)
	pe.pane("w1:p4", "shell")
	pe.exec("UPDATE panes SET orphan_notified_at='x', gc_optin=0 WHERE pane_id='w1:p4'")
	b := pe.bot("owner", "claude", "p-local")
	purpose := "dev server"
	out, err := pe.p.Adopt(context.Background(), "w1:p4", "local", AdoptIn{OwnerBotID: &b, Purpose: &purpose})
	if err != nil {
		t.Fatal(err)
	}
	if out["owner_bot_id"] != b || out["project_id"] != "p-local" || out["purpose"] != purpose || out["gc_optin"] != false {
		t.Fatal(out)
	}
	if _, ok := out["alias"]; ok {
		t.Fatal("row_json carries no alias")
	}
	if pe.count("SELECT owner_adopted FROM panes WHERE pane_id='w1:p4'") != 1 || pe.count("SELECT COUNT(*) FROM panes WHERE pane_id='w1:p4' AND orphan_notified_at IS NULL") != 1 {
		t.Fatal("adopted and orphan notice cleared")
	}
	out, err = pe.p.Adopt(context.Background(), "w1:p4", "local", AdoptIn{AllowGC: true})
	if err != nil || out["gc_optin"] != true || out["owner_bot_id"] != b {
		t.Fatal(out, err)
	}
	missing := "nope"
	_, err = pe.p.Adopt(context.Background(), "w1:p4", "local", AdoptIn{OwnerBotID: &missing})
	if lc := lcKind(t, err, ports.LcNotFound); lc.Message != "bot" {
		t.Fatal(lc)
	}
	_, err = pe.p.Adopt(context.Background(), "w1:none", "local", AdoptIn{})
	if lc := lcKind(t, err, ports.LcNotFound); lc.Message != "pane" {
		t.Fatal(lc)
	}
	if len(pe.side.announced) != 2 {
		t.Fatal(pe.side.announced)
	}
}

func TestAliasIsUserDisplayMetadataKeyedByIdentity(t *testing.T) {
	pe := newPaneEnv(t)
	pe.pane("w1:p5", "shell")
	for _, bad := range []string{strings.Repeat("字", 121), "a\tb", "a\x7fb"} {
		_, err := pe.p.SetAlias(context.Background(), "w1:p5", "local", bad)
		if lc := lcKind(t, err, ports.LcBad); lc.Message != msgAliasInvalid {
			t.Fatal(lc)
		}
	}
	out, err := pe.p.SetAlias(context.Background(), "w1:p5", "local", "  "+strings.Repeat("字", 120)+"  ")
	if err != nil || out["alias"] != strings.Repeat("字", 120) {
		t.Fatal(out, err)
	}
	if got := pe.strings("SELECT key FROM pane_aliases"); !reflect.DeepEqual(got, []string{`["local",null,["command",null]]`}) {
		t.Fatal(got)
	}
	if _, err := pe.p.SetAlias(context.Background(), "w1:p5", "local", "api"); err != nil || pe.count("SELECT COUNT(*) FROM pane_aliases WHERE alias='api'") != 1 {
		t.Fatal(err)
	}
	out, err = pe.p.SetAlias(context.Background(), "w1:p5", "local", "   ")
	if err != nil || out["alias"] != nil || pe.count("SELECT COUNT(*) FROM pane_aliases") != 0 {
		t.Fatal(out, err)
	}
	n := 0
	for _, ev := range pe.events.snapshot() {
		if ev.kind == "panes_changed" && ev.data["host"] == "local" {
			n++
		}
	}
	if n != 3 {
		t.Fatal(n)
	}
	_, err = pe.p.SetAlias(context.Background(), "w1:none", "local", "x")
	lcKind(t, err, ports.LcNotFound)
}

func TestAPaneHostThatCannotBeReachedIsReportedAsIs(t *testing.T) {
	pe := newPaneEnv(t)
	pe.p.deps.Hosts = paneHosts{err: &ports.LcError{Kind: ports.LcUnavailable, Message: "host offline"}}
	_, err := pe.p.Focus(context.Background(), "w1:p1", "far")
	lcKind(t, err, ports.LcUnavailable)
	pe.p.deps.Hosts = paneHosts{err: errInjected}
	_, err = pe.p.Focus(context.Background(), "w1:p1", "far")
	lcKind(t, err, ports.LcUpstream)
}

func TestFactsFromFollowsTheRustRules(t *testing.T) {
	t.Parallel()
	big := int64(1) << 40
	if _, ok := factsFrom(ports.HerdrPaneShell{ShellPID: &big}, "", "p"); ok {
		t.Fatal("an out-of-range shell pid is unknown")
	}
	if _, ok := factsFrom(ports.HerdrPaneShell{}, "", "p"); ok {
		t.Fatal("no shell pid is unknown")
	}
	pid := int64(500)
	f, ok := factsFrom(ports.HerdrPaneShell{ShellPID: &pid, ForegroundProcesses: []ports.HerdrProcessInfo{{PID: i64p(500), Argv: []string{"bash"}}, {PID: i64p(9), Argv: []string{"sudo", "top"}}}}, "500 1 100 bash\n", "p")
	if !ok || f.ShellOnly || f.Foreground == nil || *f.Foreground != "sudo top" {
		t.Fatal(f)
	}
	argv0 := "/usr/bin/vim"
	f, ok = factsFrom(ports.HerdrPaneShell{ShellPID: &pid, ForegroundProcesses: []ports.HerdrProcessInfo{{Argv0: &argv0}}}, "500 1 100 bash\n", "p")
	if !ok || f.ShellOnly || f.Foreground == nil || *f.Foreground != argv0 {
		t.Fatalf("empty argv falls back to argv0, and a process with no pid is not the shell: %+v", f)
	}
	f, ok = factsFrom(ports.HerdrPaneShell{ShellPID: &pid, ForegroundProcesses: []ports.HerdrProcessInfo{{PID: i64p(500), Argv: []string{"bash"}}}}, "500 1 100 bash\n", "p")
	if !ok || !f.ShellOnly || f.Foreground != nil {
		t.Fatalf("only the shell itself in the foreground is shell-only: %+v", f)
	}
	if classify(nil, nil) != "shell" || classify(nil, []uint16{1}) != "service" {
		t.Fatal("classify")
	}
}

func TestAZeroOrIncompletePanesFailsClosed(t *testing.T) {
	t.Parallel()
	var z *Panes
	if _, err := z.Focus(context.Background(), "p", ""); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	var zv Panes
	if _, err := zv.CloseTracked(context.Background(), "", "p", true); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	if _, err := zv.Adopt(context.Background(), "p", "", AdoptIn{}); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	if _, err := zv.SetAlias(context.Background(), "p", "", ""); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	if _, err := NewPanes(PaneDeps{}); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
}

func TestCloseRefusesReusedPaneWhenWorkspaceOrTabMismatchesAndTriggersReconcile(t *testing.T) {
	for _, tc := range []struct {
		name      string
		workspace string
		tab       string
	}{
		{name: "WorkspaceMismatch", workspace: "w2", tab: "w1:t1"},
		{name: "TabMismatch", workspace: "w1", tab: "w1:t2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pe := newPaneEnv(t)
			var reconciled []string
			pe.p.deps.Reconcile = func(host string) { reconciled = append(reconciled, host) }
			pe.pane("w1:p1", "shell")
			pe.exec("UPDATE panes SET workspace_id='w1', tab_id='w1:t1' WHERE pane_id='w1:p1'")
			pe.herdr.SetPane(ports.HerdrPaneInfo{ID: "w1:p1", WorkspaceID: tc.workspace, TabID: tc.tab})
			pid := int64(500)
			pe.herdr.shells["w1:p1"] = ports.HerdrPaneShell{ShellPID: &pid}
			pe.probe.dump = "500 1 100 bash\n"

			_, err := pe.p.CloseTracked(context.Background(), "local", "w1:p1", false)
			lc := lcKind(t, err, ports.LcConflict)
			if lc.Body["reason"] != "pane_reused" || lc.Body["pane_id"] != "w1:p1" || lc.Body["message"] == "" {
				t.Fatalf("unexpected conflict body: %v", lc.Body)
			}
			_, err = pe.p.CloseTracked(context.Background(), "local", "w1:p1", true)
			lc = lcKind(t, err, ports.LcConflict)
			if lc.Body["reason"] != "pane_reused" {
				t.Fatalf("confirmed close must still refuse reused pane: %v", lc.Body)
			}
			if pe.rows("w1:p1") != 1 {
				t.Fatal("refused close keeps the row")
			}
			for _, c := range pe.herdr.CallsSnapshot() {
				if c.Method == "pane.close" || c.Method == "pane.shell" {
					t.Fatalf("unexpected herdr call on reused pane: %+v", c)
				}
			}
			if !reflect.DeepEqual(reconciled, []string{"local", "local"}) {
				t.Fatalf("reconciled=%v, want [local local]", reconciled)
			}
		})
	}
}

func i64p(v int64) *int64 { return &v }
