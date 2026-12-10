//go:build linux

package hostexec

import (
	"context"
	"os"
	"os/exec"
	"time"
)

const sandboxProbeTimeout = 5 * time.Second

func (p *Port) SandboxInstalled() bool {
	st, err := os.Stat(bwrapPath)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

func (p *Port) SandboxUserNamespace(ctx context.Context) bool {
	return probeUserNamespace(ctx, bwrapPath, sandboxProbeTimeout)
}

func probeUserNamespace(ctx context.Context, binary string, timeout time.Duration) bool {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, binary, "--unshare-user", "--ro-bind", "/", "/", "/usr/bin/true")
	cmd.Env = []string{}
	cmd.WaitDelay = time.Second
	return cmd.Run() == nil
}
