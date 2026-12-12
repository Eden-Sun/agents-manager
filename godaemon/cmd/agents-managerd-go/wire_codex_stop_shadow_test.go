package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/miscwrites"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func TestShadowStopHookCannotResolveTheLocalHomeAndWritesNothingOutsideTheShadowRoot(t *testing.T) {
	c := shadowCore(t, nil)
	sh, err := c.stopHook()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if home, err := sh.Hosts.HomeOf(ctx, hosts.LocalHost); err == nil {
		t.Fatalf("shadow resolved the local home to %q; the stop hook would then read and write the real Codex home", home)
	}
	outside := filepath.Join(t.TempDir(), "codex-home", ".codex")
	target := miscwrites.StopTarget{Host: hosts.LocalHost, CodexHome: outside, Command: "/bin/true"}
	if err := sh.Files.InstallAndTrust(ctx, target, "0.173.0"); err == nil {
		t.Fatal("shadow installed the stop hook outside its root")
	}
	if _, err := os.Stat(outside); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a Codex home outside the shadow root was created: stat err = %v", err)
	}
}
