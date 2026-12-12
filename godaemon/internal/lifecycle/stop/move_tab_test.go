package stop

import (
	"context"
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
