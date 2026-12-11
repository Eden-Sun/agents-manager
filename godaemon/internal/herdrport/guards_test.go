package herdrport

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func kind(err error) ports.PortErrorKind {
	var pe *ports.PortError
	if !errors.As(err, &pe) {
		return ""
	}
	return pe.Kind
}

func TestAFenceLookupErrorIsReportedAsItself(t *testing.T) {
	c := herdr.NewClient("/nonexistent")
	boom := errors.New("fence table locked")
	h := &Hosts{Fences: fakeFences{err: boom}, Sessions: fakeSessions{session: "agm", connected: true},
		Routes: fakeRoutes{host: c, sessions: map[ports.SessionID]*herdr.Client{"agm": c}}}
	_, _, err := h.ClientFor(context.Background(), "local")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || lc.Message != boom.Error() || !errors.Is(err, boom) {
		t.Fatal(err)
	}
}

func TestAFenceCheckThatFailsReturnsItsOwnError(t *testing.T) {
	p, fence := newPort(t, &fakeHerdr{reply: wireReplies})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.PaneList(ctx, fence, "s1", ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type failingAuthority struct {
	fakeAuthority
	err error
}

func (a *failingAuthority) RunIfCurrent(context.Context, ports.HostFence, func(context.Context) error) (bool, error) {
	return false, a.err
}

func TestAFenceRunErrorIsNotReportedAsAnExpiredFence(t *testing.T) {
	f := &fakeHerdr{reply: wireReplies}
	p, fence := newPort(t, f)
	boom := errors.New("authority store down")
	p.Authority = &failingAuthority{err: boom}
	if _, err := p.PaneList(context.Background(), fence, "s1", ""); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if len(f.methods()) != 0 {
		t.Fatal(f.methods())
	}
}

func TestAHerdrErrorInsideTheHeldFenceIsNotSwallowed(t *testing.T) {
	f := &fakeHerdr{reply: func(string, map[string]any) (any, *[2]string) { return nil, &[2]string{"busy", "no"} }}
	p, fence := newPort(t, f)
	ran, err := p.Authority.RunIfCurrent(context.Background(), fence, func(ctx context.Context) error {
		if err := p.PaneSendKeys(ctx, fence, "s1", "w1:p1", []string{"Enter"}); kind(err) != ports.PortUnavailable {
			return errors.New("refusal swallowed inside the held fence")
		}
		return nil
	})
	if !ran || err != nil {
		t.Fatal(ran, err)
	}
}

func TestAPingRefusesAnUnknownHostOrAMissingConnection(t *testing.T) {
	p, fence := newPort(t, &fakeHerdr{reply: wireReplies})
	ctx := context.Background()
	if _, err := p.Ping(ctx, ports.HostFence{HostID: "mac2", Generation: 1}); kind(err) != ports.PortNotFound {
		t.Fatal(err)
	}
	p.Routes = fakeRoutes{}
	if _, err := p.Ping(ctx, fence); kind(err) != ports.PortUnavailable {
		t.Fatal(err)
	}
}

func TestARefusedSubscribeReturnsNoSubscription(t *testing.T) {
	p, fence := newPort(t, &fakeHerdr{reply: wireReplies})
	p.Authority.(*fakeAuthority).stale = true
	sub, err := p.Subscribe(context.Background(), fence, "s1", nil)
	if err == nil || sub != nil {
		t.Fatal(sub, err)
	}
}

func TestAProcessInfoErrorIsNotAnEmptyList(t *testing.T) {
	p, fence := newPort(t, &fakeHerdr{reply: func(string, map[string]any) (any, *[2]string) { return nil, &[2]string{"busy", "no"} }})
	if procs, err := p.PaneProcessInfo(context.Background(), fence, "s1", "w1:p1"); kind(err) != ports.PortUnavailable || procs != nil {
		t.Fatal(procs, err)
	}
}

func TestNilInputsMapToNil(t *testing.T) {
	if unavailable(nil) != nil {
		t.Fatal("nil error wrapped")
	}
	if out := mapSlice[int, int](nil, func(i int) int { return i }); out != nil {
		t.Fatal(out)
	}
	if deref(nil) != "" {
		t.Fatal("deref nil")
	}
}
