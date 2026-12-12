package quota

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type grokWithoutStatus struct{ *portstest.FakeHerdrPort }

func (g grokWithoutStatus) PaneGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, pane string) (*ports.HerdrPaneInfo, error) {
	info, err := g.FakeHerdrPort.PaneGet(ctx, fence, session, pane)
	if info != nil {
		info.AgentStatus = nil
	}
	return info, err
}

func TestCancelingWhileGrokHasNoStatusStillClosesTheWorkspace(t *testing.T) {
	deps, _, store, _ := grokFixture(t)
	herdr := portstest.NewFakeHerdrPort(portstest.NewCallLog())
	fence := ports.HostFence{HostID: "m4p", Generation: 7}
	session := ports.SessionID("probe-test")
	deps.Client = func(ctx context.Context, got ports.HostFence) (ProbeClient, error) {
		if got != fence {
			t.Errorf("fence = %+v, want %+v", got, fence)
		}
		return ProbeClient{Herdr: grokHerdr{ctx: ctx, pane: HerdrProbePane{Herdr: grokWithoutStatus{herdr}, Fence: got, Session: session}}, Socket: grokTestSocket}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var waits []time.Duration
	deps.Sleep = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		cancel()
		return ctx.Err()
	}
	ok, err := deps.RefreshGrok(ctx, string(fence.HostID))
	if ok || !errors.Is(err, context.Canceled) || len(store.got) != 0 {
		t.Fatalf("probe = %v/%v; quota writes = %v", ok, err, store.got)
	}
	if !reflect.DeepEqual(waits, []time.Duration{500 * time.Millisecond}) {
		t.Fatalf("waits = %v, expected polling to wait for status", waits)
	}
	calls := herdr.CallsSnapshot()
	var methods []string
	for _, call := range calls {
		if call.Fence != fence || call.Session != session {
			t.Fatalf("incorrect target: %+v", call)
		}
		methods = append(methods, call.Method)
	}
	if !reflect.DeepEqual(methods, []string{"workspace.create", "agent.start", "pane.get", "workspace.close"}) {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].Text != GrokProbeLabel || calls[1].PaneID != "pane-ws-1" || calls[2].PaneID != calls[1].PaneID || calls[3].Target != "ws-1" {
		t.Fatalf("incorrect workspace or pane: %+v", calls)
	}
}
