package herdrport

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func wantSnapshotFailure(t *testing.T, raw []byte, err error, kind ports.PortErrorKind) {
	t.Helper()
	var pe *ports.PortError
	if !errors.As(err, &pe) || pe.Kind != kind {
		t.Fatalf("SessionSnapshot error = %v, want kind %s", err, kind)
	}
	if len(raw) != 0 {
		t.Fatalf("SessionSnapshot returned %s alongside the error, want no snapshot at all", raw)
	}
}

func TestSessionSnapshotWithoutASessionConnectionFailsInsteadOfReturningAnEmptySnapshot(t *testing.T) {
	f := &fakeHerdr{reply: wireReplies}
	c := herdr.NewClient(f.serve(t))
	p := &Port{Authority: &fakeAuthority{}, Routes: fakeRoutes{host: c, sessions: map[ports.SessionID]*herdr.Client{}}}
	_, fence := newPort(t, f)
	raw, err := p.SessionSnapshot(context.Background(), fence, "s1")
	wantSnapshotFailure(t, raw, err, ports.PortConflict)
	if got := f.methods(); len(got) != 0 {
		t.Fatalf("herdr was called despite the missing session connection: %v", got)
	}
}

func TestSessionSnapshotForAnUnknownHostFailsInsteadOfReturningAnEmptySnapshot(t *testing.T) {
	f := &fakeHerdr{reply: wireReplies}
	p, _ := newPort(t, f)
	raw, err := p.SessionSnapshot(context.Background(), ports.HostFence{HostID: "gpu", Generation: 1}, "s1")
	wantSnapshotFailure(t, raw, err, ports.PortNotFound)
	if got := f.methods(); len(got) != 0 {
		t.Fatalf("herdr was called for an unknown host: %v", got)
	}
}

type staleGateAuthority struct{ fakeAuthority }

func (staleGateAuthority) IsCurrent(context.Context, ports.HostFence) (bool, error) {
	return false, nil
}

func (a staleGateAuthority) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	return true, fn(ports.WithHeldFence(ctx, fence))
}

func TestSessionSnapshotWithAStaleFenceFailsBeforeAnyRPCInsteadOfReturningAnEmptySnapshot(t *testing.T) {
	f := &fakeHerdr{reply: wireReplies}
	c := herdr.NewClient(f.serve(t))
	p := &Port{Authority: staleGateAuthority{}, Routes: fakeRoutes{host: c, sessions: map[ports.SessionID]*herdr.Client{"s1": c}}}
	raw, err := p.SessionSnapshot(context.Background(), ports.HostFence{HostID: "local", Generation: 1}, "s1")
	wantSnapshotFailure(t, raw, err, ports.PortConflict)
	if got := f.methods(); len(got) != 0 {
		t.Fatalf("herdr was called with a stale fence: %v", got)
	}
}

func TestSessionSnapshotWithAnExpiredFenceFailsInsteadOfReturningAnEmptySnapshot(t *testing.T) {
	f := &fakeHerdr{reply: wireReplies}
	c := herdr.NewClient(f.serve(t))
	p := &Port{Authority: &fakeAuthority{expired: true}, Routes: fakeRoutes{host: c, sessions: map[ports.SessionID]*herdr.Client{"s1": c}}}
	raw, err := p.SessionSnapshot(context.Background(), ports.HostFence{HostID: "local", Generation: 1}, "s1")
	wantSnapshotFailure(t, raw, err, ports.PortConflict)
	if got := f.methods(); len(got) != 0 {
		t.Fatalf("herdr was called with an expired fence: %v", got)
	}
}

func TestSessionSnapshotWithACancelledContextFailsInsteadOfReturningAnEmptySnapshot(t *testing.T) {
	f := &fakeHerdr{reply: wireReplies}
	p, fence := newPort(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw, err := p.SessionSnapshot(ctx, fence, "s1")
	if err == nil {
		t.Fatalf("SessionSnapshot with a cancelled context returned %s and no error", raw)
	}
	if len(raw) != 0 {
		t.Fatalf("SessionSnapshot returned %s alongside the error, want no snapshot at all", raw)
	}
	if got := f.methods(); len(got) != 0 {
		t.Fatalf("herdr was called with a cancelled context: %v", got)
	}
}

func TestSessionSnapshotRPCFailureFailsInsteadOfReturningAnEmptySnapshot(t *testing.T) {
	f := &fakeHerdr{reply: func(method string, _ map[string]any) (any, *[2]string) {
		if method == "session.snapshot" {
			return nil, &[2]string{"connection_lost", "herdr went away"}
		}
		return wireReplies(method, nil)
	}}
	p, fence := newPort(t, f)
	raw, err := p.SessionSnapshot(context.Background(), fence, "s1")
	wantSnapshotFailure(t, raw, err, ports.PortUnavailable)
}

func TestSessionSnapshotUnwrapsTheSnapshotAndReturnsOnlyIt(t *testing.T) {
	f := &fakeHerdr{reply: func(method string, _ map[string]any) (any, *[2]string) {
		if method == "session.snapshot" {
			return map[string]any{"type": "session_snapshot", "snapshot": map[string]any{
				"panes":      []any{},
				"workspaces": []any{},
			}}, nil
		}
		return wireReplies(method, nil)
	}}
	p, fence := newPort(t, f)
	raw, err := p.SessionSnapshot(context.Background(), fence, "s1")
	if err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	if string(raw) != `{"panes":[],"workspaces":[]}` {
		t.Fatalf("SessionSnapshot = %s, want only the unwrapped snapshot", raw)
	}
	if got := f.methods(); len(got) == 0 || got[len(got)-1] != "session.snapshot" {
		t.Fatalf("herdr calls = %v, want a session.snapshot call", got)
	}
}
