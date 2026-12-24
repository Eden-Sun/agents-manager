package observewire

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type truncatedHerdr struct{ ports.HerdrPort }

func (truncatedHerdr) PaneRead(context.Context, ports.HostFence, ports.SessionID, string, ports.PaneReadSource, uint32) (ports.HerdrPaneRead, error) {
	return ports.HerdrPaneRead{Text: "cut", PaneID: "pane", Source: "visible", Format: "text", Truncated: true}, nil
}

func TestRunClientReadKeepsTheTruncatedMark(t *testing.T) {
	c := &RunClient{herdr: truncatedHerdr{}}
	read, err := c.Read(context.Background(), "pane", "visible", 40)
	if err != nil || !read.Truncated || read.Text != "cut" {
		t.Fatalf("read = %+v, %v", read, err)
	}
}
