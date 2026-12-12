package sendwire

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type l2Herdr struct {
	*portstest.FakeHerdrPort
	plainOnly bool
	next      []ports.HerdrPaneRead
}

func (h *l2Herdr) pop() (ports.HerdrPaneRead, error) {
	r := h.next[0]
	h.next = h.next[1:]
	return r, nil
}

func (h *l2Herdr) PaneReadANSI(context.Context, ports.HostFence, ports.SessionID, string, ports.PaneReadSource, uint32) (ports.HerdrPaneRead, error) {
	if h.plainOnly {
		return ports.HerdrPaneRead{}, &herdr.HerdrError{Code: "invalid_params", Message: "unknown field `format`"}
	}
	return h.pop()
}

func (h *l2Herdr) PaneRead(context.Context, ports.HostFence, ports.SessionID, string, ports.PaneReadSource, uint32) (ports.HerdrPaneRead, error) {
	return h.pop()
}

func TestARelayReadThatIsNotTheWholeVisiblePaneIsAnErrorNotAScreen(t *testing.T) {
	for name, edit := range map[string]func(r *ports.HerdrPaneRead){
		"truncated":    func(r *ports.HerdrPaneRead) { r.Truncated = true },
		"another pane": func(r *ports.HerdrPaneRead) { r.PaneID = "pane-2" },
		"scrollback":   func(r *ports.HerdrPaneRead) { r.Source = string(ports.PaneReadRecentUnwrapped) },
	} {
		for _, format := range []string{"ansi", "text"} {
			t.Run(name+" "+format, func(t *testing.T) {
				whole := ports.HerdrPaneRead{PaneID: "pane", Source: string(ports.PaneReadVisible), Format: format, Text: "❯ hello"}
				bad := whole
				edit(&bad)
				e, in := buildEnv(t, "")
				in.RT.HerdrPort = &l2Herdr{FakeHerdrPort: e.herdr, plainOnly: format == "text", next: []ports.HerdrPaneRead{bad, whole}}
				w, err := Build(in)
				if err != nil {
					t.Fatal(err)
				}
				screens, pane, ok := w.RelayScreens(testCtx, e.run(t))
				if !ok || pane != "pane" {
					t.Fatalf("pane %q ok=%v", pane, ok)
				}
				if got, err := screens.ReadStyled(testCtx, pane); err == nil {
					t.Fatalf("a %s read was taken as the screen: %+v", name, got)
				}
				got, err := screens.ReadStyled(testCtx, pane)
				if err != nil || got != (live.Snapshot{Text: "❯ hello", Format: format}) {
					t.Fatalf("whole read: %+v, %v", got, err)
				}
			})
		}
	}
}
