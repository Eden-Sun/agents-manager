package hostauth

import (
	"context"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func TestReconnectWaitsForARunningCallbackOnTheOldGeneration(t *testing.T) {
	m := New("/home/me", Hooks{})
	m.Apply([]hosts.HostCfg{box("a")})
	f := capture(t, m, "box")
	inside := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ran, err := m.RunIfCurrent(context.Background(), f, func(ctx context.Context) error {
			close(inside)
			<-release
			if !current(t, m, f) {
				t.Error("generation moved while the callback held the gate")
			}
			return nil
		})
		if !ran || err != nil {
			t.Errorf("run: %v %v", ran, err)
		}
	}()
	<-inside
	reconnected := make(chan uint64, 1)
	go func() {
		next, ok := m.Reconnect("box")
		if !ok {
			t.Error("reconnect refused")
		}
		reconnected <- next.Generation
	}()
	select {
	case <-reconnected:
		t.Fatal("reconnect must wait for the running callback")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case gen := <-reconnected:
		if gen != f.Generation+1 {
			t.Fatalf("generation = %d, want %d", gen, f.Generation+1)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock")
	}
	wg.Wait()
	if current(t, m, f) {
		t.Fatal("old fence survived the reconnect")
	}
}

func TestReconnectReturnsNoTicketSoHostChangedMustTakeAFenceFirst(t *testing.T) {
	ctx := context.Background()
	m := New("/home/me", Hooks{})
	m.Apply([]hosts.HostCfg{box("a")})
	before := capture(t, m, "box")
	if !claim(t, m, before) {
		t.Fatal("first claim")
	}
	next, ok := m.Reconnect("box")
	if !ok || next.Ticket != 0 {
		t.Fatalf("reconnect fence = %+v, want Ticket 0", next)
	}
	if claim(t, m, next) {
		t.Fatal("a ticketless reconnect fence must not be able to publish")
	}
	f, err := m.Fence(ctx, "box")
	if err != nil || f == nil || f.Generation != next.Generation || f.Ticket == 0 {
		t.Fatalf("fence after reconnect: %+v %v", f, err)
	}
	if !claim(t, m, *f) {
		t.Fatal("a fresh fence after reconnect must publish")
	}
}

func TestCachedHomeNeverProbesAndIsUnknownUntilSomeoneAsked(t *testing.T) {
	m := New("/home/me", Hooks{})
	m.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "u@gpu", SSHPort: 22, HerdrSession: "s"}})
	if h, ok := m.CachedHome(hosts.LocalHost); !ok || h != "/home/me" {
		t.Fatalf("local home = %q %v", h, ok)
	}
	if _, ok := m.CachedHome("gpu"); ok {
		t.Fatal("a remote home nobody asked for is unknown")
	}
	if _, ok := m.CachedHome("nope"); ok {
		t.Fatal("an unknown host has no home")
	}
	ctx := context.Background()
	fence, err := m.Fence(ctx, "gpu")
	if err != nil || fence == nil {
		t.Fatal(err)
	}
	if ok, err := m.RecordSession(ctx, *fence, "/home/u", netip.Addr{}); err != nil || !ok {
		t.Fatalf("record = %v %v", ok, err)
	}
	if h, ok := m.CachedHome("gpu"); !ok || h != "/home/u" {
		t.Fatalf("remote home after a probe = %q %v", h, ok)
	}
	m.Remove("gpu")
	if _, ok := m.CachedHome("gpu"); ok {
		t.Fatal("a removed host has no home")
	}
}
