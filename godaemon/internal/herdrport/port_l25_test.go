package herdrport

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestL25AgentStartWithExpiredFenceNeverReachesHerdr(t *testing.T) {
	f := &fakeHerdr{reply: func(string, map[string]any) (any, *[2]string) {
		return map[string]any{"agent": agentWire("b1")}, nil
	}}
	client := herdr.NewClient(f.serve(t))
	auth := &fakeAuthority{expired: true}
	p := &Port{Authority: auth, Routes: fakeRoutes{host: client, sessions: map[ports.SessionID]*herdr.Client{"s1": client}}}
	fence := ports.HostFence{HostID: "local", Generation: 1}
	_, err := p.AgentStart(context.Background(), fence, "s1", "b1", "claude", "w1:p1", nil, 1000)
	var pe *ports.PortError
	if !errors.As(err, &pe) || pe.Kind != ports.PortConflict {
		t.Fatalf("expired fence agent.start = %v", err)
	}
	if len(f.methods()) != 0 {
		t.Fatalf("nothing must reach herdr under an expired fence: %v", f.methods())
	}
}
