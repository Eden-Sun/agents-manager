package portstest

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var _ ports.HostAuthority = (*FakeHostAuthority)(nil)

func TestHostAuthorityCurrentFollowsGenerationAndRetire(t *testing.T) {
	ctx := context.Background()
	auth := NewFakeHostAuthority(NewCallLog())
	auth.SetLive("m4p", 2)

	if ok, err := auth.IsCurrent(ctx, ports.HostFence{HostID: "m4p", Generation: 1, Ticket: 1}); err != nil || ok {
		t.Fatalf("stale generation: ok=%v err=%v, want false", ok, err)
	}
	if ok, err := auth.IsCurrent(ctx, ports.HostFence{HostID: "m4p", Generation: 2, Ticket: 1}); err != nil || !ok {
		t.Fatalf("live generation: ok=%v err=%v, want true", ok, err)
	}
	auth.Retire("m4p")
	if ok, _ := auth.IsCurrent(ctx, ports.HostFence{HostID: "m4p", Generation: 2, Ticket: 1}); ok {
		t.Fatal("retired host must not be current")
	}
}

func TestHostAuthorityClaimPublishOncePerTicketNeverOlder(t *testing.T) {
	ctx := context.Background()
	auth := NewFakeHostAuthority(NewCallLog())
	newer := ports.HostFence{HostID: "m4p", Generation: 1, Ticket: 2}
	older := ports.HostFence{HostID: "m4p", Generation: 1, Ticket: 1}

	if ok, err := auth.ClaimPublish(ctx, newer); err != nil || !ok {
		t.Fatalf("first claim: ok=%v err=%v", ok, err)
	}
	if ok, _ := auth.ClaimPublish(ctx, newer); ok {
		t.Fatal("same ticket must not publish twice")
	}
	if ok, _ := auth.ClaimPublish(ctx, older); ok {
		t.Fatal("older ticket finishing after a newer publish must be discarded")
	}
}

func TestHostAuthorityHomeAndErrors(t *testing.T) {
	ctx := context.Background()
	auth := NewFakeHostAuthority(NewCallLog())
	fence := ports.HostFence{HostID: "m4p", Generation: 1, Ticket: 1}

	if _, err := auth.Home(ctx, fence); err == nil {
		t.Fatal("unknown host HOME must be an error, never a borrowed default")
	}
	auth.SetHome("m4p", "/Users/edan")
	if home, err := auth.Home(ctx, fence); err != nil || home != "/Users/edan" {
		t.Fatalf("home=%q err=%v", home, err)
	}
	boom := errors.New("boom")
	auth.SetErr(boom)
	if _, err := auth.IsCurrent(ctx, fence); !errors.Is(err, boom) {
		t.Fatalf("IsCurrent err=%v, want boom", err)
	}
}
