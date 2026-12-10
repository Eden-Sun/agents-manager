package herdrport

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeFences struct {
	fence *ports.HostFence
	err   error
}

func (f fakeFences) CurrentFence(context.Context, ports.HostID) (*ports.HostFence, error) {
	return f.fence, f.err
}

type fakeSessions struct {
	session   string
	connected bool
}

func (s fakeSessions) SessionForHost(context.Context, string) string { return s.session }
func (s fakeSessions) SessionConnected(context.Context, string, string) bool {
	return s.connected
}

func TestClientForFollowsTheRustOrderOfRefusals(t *testing.T) {
	c := herdr.NewClient("/nonexistent")
	fence := &ports.HostFence{HostID: "local", Generation: 7}
	routes := fakeRoutes{host: c, sessions: map[ports.SessionID]*herdr.Client{"agm": c}}
	ctx := context.Background()
	lc := func(err error) *ports.LcError {
		var e *ports.LcError
		if !errors.As(err, &e) {
			t.Fatalf("not an LcError: %v", err)
		}
		return e
	}
	h := &Hosts{Fences: fakeFences{fence: fence}, Sessions: fakeSessions{session: "agm", connected: true}, Routes: routes}
	if _, _, err := h.ClientFor(ctx, "mac2"); lc(err).Kind != ports.LcNotFound || lc(err).Message != "host" {
		t.Fatalf("unknown host: %v", err)
	}
	for _, c := range []struct {
		h    *Hosts
		want string
	}{
		{&Hosts{Fences: fakeFences{fence: fence}, Sessions: fakeSessions{}, Routes: routes}, "host `local` has no Herdr session configured"},
		{&Hosts{Fences: fakeFences{fence: fence}, Sessions: fakeSessions{session: "agm"}, Routes: routes}, "host `local` is not connected"},
		{&Hosts{Fences: fakeFences{fence: fence}, Sessions: fakeSessions{session: "other", connected: true}, Routes: routes}, "Herdr session `other` for host `local` is not configured"},
		{&Hosts{Fences: fakeFences{}, Sessions: fakeSessions{session: "agm", connected: true}, Routes: routes}, "host `local` is not connected"},
	} {
		_, _, err := c.h.ClientFor(ctx, "local")
		if e := lc(err); e.Kind != ports.LcUpstream || e.Message != c.want {
			t.Errorf("got %v, want %q", err, c.want)
		}
	}
	got, session, err := h.ClientFor(ctx, "local")
	if err != nil || got != *fence || session != "agm" || h.SessionForHost(ctx, "local") != "agm" {
		t.Fatalf("ok = %+v %q %v", got, session, err)
	}
}
