package herdrport

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type l25GateAuthority struct {
	*fakeAuthority
	gate sync.RWMutex
}

func (a *l25GateAuthority) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	a.gate.RLock()
	defer a.gate.RUnlock()
	a.runs++
	if a.stale || a.expired {
		return false, ctx.Err()
	}
	return true, fn(ports.WithHeldFence(ctx, fence))
}

func TestL25AgentStartInsideHeldFenceDoesNotRetakeTheGateWhileAWriterWaits(t *testing.T) {
	f := &fakeHerdr{reply: func(method string, _ map[string]any) (any, *[2]string) {
		if method == "agent.start" {
			return map[string]any{"agent": agentWire("b1")}, nil
		}
		return map[string]any{}, nil
	}}
	client := herdr.NewClient(f.serve(t))
	auth := &l25GateAuthority{fakeAuthority: &fakeAuthority{}}
	p := &Port{Authority: auth, Routes: fakeRoutes{host: client, sessions: map[ports.SessionID]*herdr.Client{"s1": client}}}
	fence := ports.HostFence{HostID: "local", Generation: 1}
	inside := make(chan struct{})
	release := make(chan struct{})
	startErr := make(chan error, 1)
	go func() {
		_, err := auth.RunIfCurrent(context.Background(), fence, func(held context.Context) error {
			close(inside)
			<-release
			_, err := p.AgentStart(held, fence, "s1", "b1", "claude", "w1:p1", nil, 1000)
			return err
		})
		startErr <- err
	}()
	<-inside
	writerDone := make(chan struct{})
	go func() {
		auth.gate.Lock()
		close(writerDone)
		auth.gate.Unlock()
	}()
	deadline := time.Now().Add(5 * time.Second)
	for auth.gate.TryRLock() {
		auth.gate.RUnlock()
		if time.Now().After(deadline) {
			t.Fatal("the writer never queued behind the held fence")
		}
		time.Sleep(2 * time.Millisecond)
	}
	select {
	case <-writerDone:
		t.Fatal("the writer must wait behind the held fence")
	default:
	}
	close(release)
	select {
	case err := <-startErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent.start under a held fence deadlocked behind the waiting writer")
	}
	<-writerDone
	if auth.runs != 1 {
		t.Fatalf("the port must not retake the fence inside an outer RunIfCurrent, runs=%d", auth.runs)
	}
	if got := f.methods(); !slices.Contains(got, "agent.start") {
		t.Fatalf("methods=%v", got)
	}
}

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
