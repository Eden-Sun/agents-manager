package runwire

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/attachsweep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const StepReconcileAttachments = 170

type attachHosts struct{ B *Base }

func (h attachHosts) IsRemote(_ context.Context, host string) bool {
	if host == LocalHost {
		return false
	}
	if late, ok := h.B.Auth.(LateAuthority); ok && late.inner() == nil {
		return true
	}
	_, ok := h.B.Auth.Resolve(host)
	return ok
}

func (h attachHosts) Exec(ctx context.Context, host, script string) error {
	fence, err := h.B.fence(ctx, host)
	if err != nil {
		return err
	}
	if fence == nil {
		return fmt.Errorf("host %s has no current fence", host)
	}
	res, err := h.B.RT.HostExec.Exec(ctx, *fence, script, nil)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("remote attachment remove exited %d: %s", res.ExitCode, res.Stderr)
	}
	return nil
}

type attachFiles struct{ fs ports.LocalFS }

func (f attachFiles) Remove(ctx context.Context, path string) error { return f.fs.Remove(ctx, path) }

func (b *Base) AttachDeps() attachsweep.Deps {
	return attachsweep.Deps{Store: b.Store, Files: attachFiles{b.RT.LocalFS}, Hosts: attachHosts{b}}
}

func (b *Base) ReconcileAttachments(ctx context.Context) error {
	attachsweep.ReconcileOrphans(ctx, b.AttachDeps())
	return nil
}

func (r *Run) attachLoop(ctx context.Context) {
	for {
		attachsweep.SweepUnreferenced(ctx, r.Base.AttachDeps(), attachsweep.UnreferencedKeepSecs)
		select {
		case <-ctx.Done():
			return
		case <-r.Base.RT.Clock.After(attachsweep.SweepEvery):
		}
	}
}
