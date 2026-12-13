package stop

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type movingTabs struct {
	*fakeHerdr
	remaining uint32
}

func (h movingTabs) PaneMoveToNewTab(ctx context.Context, f ports.HostFence, session ports.SessionID, pane, label string) (string, string, error) {
	next, old, err := h.fakeHerdr.PaneMoveToNewTab(ctx, f, session, pane, label)
	h.tabs = []ports.HerdrTabInfo{{ID: "other", WorkspaceID: "ws"}, {ID: old, WorkspaceID: "ws", PaneCount: h.remaining}}
	return next, old, err
}

func TestMoveRechecksOnlyThePreviousTabForEmptiness(t *testing.T) {
	for _, tc := range []struct {
		name      string
		remaining uint32
		closes    int
	}{{"empty", 0, 1}, {"occupied", 1, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.h.tabs[0].PaneCount = 2
			e.s.d.Herdr = movingTabs{e.h, tc.remaining}
			if err := e.s.MovePaneToOwnTab(t.Context(), "b"); err != nil {
				t.Fatal(err)
			}
			if e.h.count("pane.move") != 1 || e.h.count("tab.close:tab") != tc.closes || e.h.count("tab.close:other") != 0 || e.h.count("tab.close:tab-new") != 0 {
				t.Fatal(e.h.calls)
			}
		})
	}
}

func TestMoveThatFailsToRecordTheNewTabReturnsUpstreamWithoutAnnouncingSuccess(t *testing.T) {
	e := newEnv(t)
	e.h.tabs[0].PaneCount = 2
	e.exec("CREATE TRIGGER refuse_move BEFORE UPDATE OF tab_id ON runs BEGIN SELECT RAISE(ABORT,'tab write refused'); END")
	err := e.s.MovePaneToOwnTab(t.Context(), "b")
	reason(t, err, ports.LcUpstream)
	if e.h.count("pane.move") != 1 || e.str("SELECT tab_id FROM runs WHERE id='r'") != "tab" || e.w.status != 0 {
		t.Fatalf("calls=%v status=%d", e.h.calls, e.w.status)
	}
}

type moveFaultHerdr struct {
	*fakeHerdr
	paneGetErr   error
	agentGetErr  error
	agentListErr error
	onTabList    func()
}

func (h moveFaultHerdr) PaneGet(ctx context.Context, f ports.HostFence, s ports.SessionID, id string) (*ports.HerdrPaneInfo, error) {
	if h.paneGetErr != nil {
		return nil, h.paneGetErr
	}
	return h.fakeHerdr.PaneGet(ctx, f, s, id)
}

func (h moveFaultHerdr) AgentGet(ctx context.Context, f ports.HostFence, s ports.SessionID, target string) (*ports.HerdrAgentInfo, error) {
	if h.agentGetErr != nil {
		return nil, h.agentGetErr
	}
	return h.fakeHerdr.AgentGet(ctx, f, s, target)
}

func (h moveFaultHerdr) AgentList(ctx context.Context, f ports.HostFence, s ports.SessionID) ([]ports.HerdrAgentInfo, error) {
	if h.agentListErr != nil {
		return nil, h.agentListErr
	}
	return h.fakeHerdr.AgentList(ctx, f, s)
}

func (h moveFaultHerdr) TabList(ctx context.Context, f ports.HostFence, s ports.SessionID, ws string) ([]ports.HerdrTabInfo, error) {
	if h.onTabList != nil {
		h.onTabList()
	}
	return h.fakeHerdr.TabList(ctx, f, s, ws)
}

func TestMovePaneRefusesReusedPaneAndQueryFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantKind  ports.LcErrorKind
		wantField string
		wantVal   string
		reconcile bool
		setup     func(*env)
	}{
		{
			name:      "ForeignAgentSession",
			wantKind:  ports.LcConflict,
			wantField: "reason",
			wantVal:   "pane_reused",
			reconcile: true,
			setup: func(e *env) {
				e.exec("UPDATE runs SET native_session_id='ours' WHERE id='r'")
				e.h.agents["p1"] = ports.HerdrAgentInfo{
					Name:         "proj-alfa",
					PaneID:       "p1",
					AgentSession: &ports.HerdrAgentSession{Value: "theirs"},
				}
			},
		},
		{
			name:      "MismatchedTerminalID",
			wantKind:  ports.LcConflict,
			wantField: "reason",
			wantVal:   "pane_reused",
			reconcile: true,
			setup: func(e *env) {
				e.exec("UPDATE runs SET terminal_id='term-ours' WHERE id='r'")
				theirs := "term-theirs"
				e.h.agents["p1"] = ports.HerdrAgentInfo{
					Name:       "proj-alfa",
					PaneID:     "p1",
					TerminalID: &theirs,
				}
			},
		},
		{
			name:      "MissingTerminalIDOnPane",
			wantKind:  ports.LcConflict,
			wantField: "reason",
			wantVal:   "pane_reused",
			reconcile: true,
			setup: func(e *env) {
				e.exec("UPDATE runs SET terminal_id='term-ours' WHERE id='r'")
			},
		},
		{
			name:      "DifferentAgentName",
			wantKind:  ports.LcConflict,
			wantField: "reason",
			wantVal:   "pane_reused",
			reconcile: true,
			setup: func(e *env) {
				e.h.agents["p1"] = ports.HerdrAgentInfo{Name: "someone-else", PaneID: "p1"}
			},
		},
		{
			name:      "ReusedAsPlainShell",
			wantKind:  ports.LcConflict,
			wantField: "reason",
			wantVal:   "pane_reused",
			reconcile: true,
			setup: func(e *env) {
				delete(e.h.agents, "p1")
				e.h.panes["p1"].Agent = nil
			},
		},
		{
			name:      "DifferentWorkspaceID",
			wantKind:  ports.LcConflict,
			wantField: "reason",
			wantVal:   "pane_reused",
			reconcile: true,
			setup: func(e *env) {
				e.h.panes["p1"].WorkspaceID = "ws-other"
			},
		},
		{
			name:      "SessionMovedToAnotherPane",
			wantKind:  ports.LcConflict,
			wantField: "reason",
			wantVal:   "pane_reused",
			reconcile: true,
			setup: func(e *env) {
				e.exec("UPDATE runs SET native_session_id='ours' WHERE id='r'")
				e.h.agents["p2"] = ports.HerdrAgentInfo{
					Name:         "proj-alfa",
					PaneID:       "p2",
					AgentSession: &ports.HerdrAgentSession{Value: "ours"},
				}
			},
		},
		{
			name:     "PaneGetFailure",
			wantKind: ports.LcUpstream,
			setup: func(e *env) {
				e.s.d.Herdr = moveFaultHerdr{fakeHerdr: e.h, paneGetErr: errors.New("pane lookup failed")}
			},
		},
		{
			name:     "AgentGetFailure",
			wantKind: ports.LcUpstream,
			setup: func(e *env) {
				e.s.d.Herdr = moveFaultHerdr{fakeHerdr: e.h, agentGetErr: errors.New("agent lookup failed")}
			},
		},
		{
			name:     "AgentListFailure",
			wantKind: ports.LcUpstream,
			setup: func(e *env) {
				e.exec("UPDATE runs SET native_session_id='ours' WHERE id='r'")
				e.s.d.Herdr = moveFaultHerdr{fakeHerdr: e.h, agentListErr: errors.New("agent list failed")}
			},
		},
		{
			name:      "HostSupersededFenceBeforeMove",
			wantKind:  ports.LcConflict,
			wantField: "reason",
			wantVal:   "host_superseded",
			setup: func(e *env) {
				e.s.d.Herdr = moveFaultHerdr{
					fakeHerdr: e.h,
					onTabList: func() {
						e.hosts.SetFence("local", ports.HostFence{HostID: "local", Generation: 2})
					},
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.h.tabs[0].PaneCount = 2
			tc.setup(e)
			err := e.s.MovePaneToOwnTab(t.Context(), "b")
			body := reason(t, err, tc.wantKind)
			if tc.wantField != "" && body[tc.wantField] != tc.wantVal {
				t.Fatalf("got %v, want %s=%s", body, tc.wantField, tc.wantVal)
			}
			if e.h.count("pane.move") != 0 || e.str("SELECT tab_id FROM runs WHERE id='r'") != "tab" {
				t.Fatalf("unexpected move: calls=%v tab=%s", e.h.calls, e.str("SELECT tab_id FROM runs WHERE id='r'"))
			}
			e.tasks.Wait()
			if tc.reconcile && !slices.Equal(e.w.reconciled, []ports.HostID{"local"}) {
				t.Fatalf("reconciled=%v, want [local]", e.w.reconciled)
			}
		})
	}
}

func TestMovePaneAllowsMatchingIdentity(t *testing.T) {
	e := newEnv(t)
	e.h.tabs[0].PaneCount = 2
	e.exec("UPDATE runs SET terminal_id='term-1', native_session_id='sess-1' WHERE id='r'")
	term := "term-1"
	e.h.agents["p1"] = ports.HerdrAgentInfo{
		Name:         "proj-alfa",
		PaneID:       "p1",
		TerminalID:   &term,
		AgentSession: &ports.HerdrAgentSession{Value: "sess-1"},
	}
	if err := e.s.MovePaneToOwnTab(t.Context(), "b"); err != nil {
		t.Fatal(err)
	}
	if e.h.count("pane.move") != 1 || e.str("SELECT tab_id FROM runs WHERE id='r'") != "tab-new" {
		t.Fatalf("calls=%v tab=%s", e.h.calls, e.str("SELECT tab_id FROM runs WHERE id='r'"))
	}
}
