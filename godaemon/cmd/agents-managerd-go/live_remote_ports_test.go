package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/sendwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestLiveRemoteAssemblyFixes(t *testing.T) {
	t.Run("live", func(t *testing.T) {
		opts := shadowOptions(t)
		opts.mode = ports.ModeLive
		c, err := newShadowCore(opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.closeShadowResources)
		t.Cleanup(func() { c.state.Stop(); c.state.Wait() })
		t.Cleanup(releaseRouteRuntimes)
		home := t.TempDir()
		t.Setenv("HOME", home)
		c.rt = newRuntimeSet(c)
		closeMaintenanceOnCleanup(t, c)
		keepLiveHTTPOffline(c)
		if err := c.wireDomains(); err != nil {
			t.Fatal(err)
		}

		ctx := context.Background()
		fence, err := c.hosts.auth.Fence(ctx, "local")
		if err != nil || fence == nil {
			t.Fatalf("local fence: %v %v", fence, err)
		}
		res, err := c.rt.HostExec.Exec(ctx, *fence, "printf ok", nil)
		if runtime.GOOS == "windows" {
			if err == nil || !strings.Contains(err.Error(), "unsupported_on_windows: POSIX shell execution") {
				t.Fatalf("local HostExec should refuse POSIX shell execution: res=%+v err=%v", res, err)
			}
		} else if err != nil || res.Stdout != "ok" {
			t.Fatalf("local HostExec with live fence failed: res=%+v err=%v", res, err)
		}

		if _, ok := c.rt.HerdrPort.(sendwire.AgentPrompter); !ok {
			t.Fatalf("live HerdrPort %T does not implement AgentPrompter", c.rt.HerdrPort)
		}

		sock := filepath.Join(home, ".config", "herdr", "sessions", "default", "herdr.sock")
		if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, ok := c.hostEventInputs().Sessions.Client(ctx, "local", "default"); !ok {
			t.Fatal("live hostEventInputs().Sessions.Client must resolve local session client")
		}

		if out, ok, err := c.rt.Transcripts.RemoteCodexRolloutRead(ctx, "no-such-run", "no-such-bot", "s1", nil, 1); err != nil || ok || out != nil {
			t.Fatalf("live RemoteCodexRolloutRead must delegate to remoterollout, got out=%+v ok=%v err=%v", out, ok, err)
		}
	})

	t.Run("replay", func(t *testing.T) {
		replay := shadowCore(t, nil)
		ctx := context.Background()
		if _, ok := replay.hostEventInputs().Sessions.Client(ctx, "local", "default"); ok {
			t.Fatal("shadow hostEventInputs().Sessions.Client must stay disabled")
		}
		if _, _, err := replay.rt.Transcripts.RemoteCodexRolloutRead(ctx, "r1", "b1", "s1", nil, 1); err == nil {
			t.Fatal("shadow RemoteCodexRolloutRead must stay refused")
		}
	})
}
