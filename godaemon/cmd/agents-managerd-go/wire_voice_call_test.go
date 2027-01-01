package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

type recoveryBots struct {
	voicecall.Bots
	entered chan struct{}
	release chan struct{}
}

func (b recoveryBots) Bot(ctx context.Context, id string) (voicecall.Bot, error) {
	close(b.entered)
	if b.release == nil {
		panic("recovery bot lookup failed")
	}
	select {
	case <-b.release:
		return voicecall.Bot{}, nil
	case <-ctx.Done():
		return voicecall.Bot{}, ctx.Err()
	}
}

type unavailableCallAudio struct{ voicecall.Audio }

func (unavailableCallAudio) Ready(string) bool { return false }

func startVoiceRecovery(t *testing.T, release chan struct{}) (*voicecall.Pool, string) {
	t.Helper()
	c := shadowCore(t, nil)
	c.opts.live, c.opts.shadowRun = true, true
	c.recover, c.loops = nil, nil
	dir := t.TempDir()
	if err := os.MkdirAll(voicecall.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(voicecall.Dir(dir), "owner.json")
	if err := os.WriteFile(path, []byte(`{"bot_id":"old","run_id":"run"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := c.wireVoiceCalls(dir)
	b := recoveryBots{entered: make(chan struct{}), release: release}
	svc.Bots, svc.Audio, svc.HostOf = b, unavailableCallAudio{}, nil
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); c.state.Stop(); c.state.Wait(); c.opts.live = false })
	if err := c.start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("voice loop never attempted recovery")
	}
	return c.calls, path
}

func TestVoiceCallRecoveryPanicReleasesAdmission(t *testing.T) {
	svc, _ := startVoiceRecovery(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, _, no := svc.Start(ctx, "new"); no == nil || no.Reason != voicecall.RefuseNoAudio {
		t.Fatal("panic stranded admission", no)
	}
}

func TestVoiceCallRecoveryWaitsOnlyAtAdmission(t *testing.T) {
	release := make(chan struct{})
	svc, path := startVoiceRecovery(t, release)
	short, stop := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer stop()
	if _, _, no := svc.Start(short, "new"); no == nil || no.Reason != voicecall.RefuseEnding || short.Err() == nil {
		t.Fatal("call did not wait for recovery", no)
	}
	close(release)
	if _, _, no := svc.Start(t.Context(), "new"); no == nil || no.Reason != voicecall.RefuseNoAudio {
		t.Fatal("call did not reach normal audio checks after recovery", no)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("old record remains", err)
	}
}

func TestVoiceCallRecoveryGateDoesNotStrandCalls(t *testing.T) {
	c := shadowCore(t, nil)
	check := func(s *voicecall.Pool) {
		t.Helper()
		s.Audio, s.HostOf = unavailableCallAudio{}, nil
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if _, _, no := s.Start(ctx, "new"); no == nil || no.Reason != voicecall.RefuseNoAudio {
			t.Fatal("admission still blocked", no)
		}
	}
	check(c.calls)
	c.opts.live = true
	t.Cleanup(func() { c.opts.live = false })
	c.loops = nil
	svc := c.wireVoiceCalls(t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.loops[0].run(ctx)
	check(svc)
}
