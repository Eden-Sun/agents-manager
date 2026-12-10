package runwire

import (
	"context"
	"io/fs"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/spoolreplay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const SpoolMaxOutput int64 = 256 << 20

type SpoolHosts struct{ B *Base }

var _ spoolreplay.Hosts = SpoolHosts{}

func (h SpoolHosts) Fence(ctx context.Context, host string) (ports.HostFence, bool) {
	f, err := h.B.fence(ctx, host)
	if err != nil || f == nil || !h.B.hostConnected(ctx, *f) {
		return ports.HostFence{}, false
	}
	return *f, true
}

func (h SpoolHosts) ConnectedRemotes(ctx context.Context) []string {
	var out []string
	for _, name := range h.B.Auth.Names() {
		if name == LocalHost {
			continue
		}
		if f, err := h.B.fence(ctx, name); err == nil && f != nil && h.B.hostConnected(ctx, *f) {
			out = append(out, name)
		}
	}
	return out
}

type SpoolExec struct{ Inner ports.HostExecPort }

var _ ports.HostExecPort = SpoolExec{}

func (e SpoolExec) PortMode() ports.Mode { return e.Inner.PortMode() }

func (e SpoolExec) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	return e.Inner.Exec(ports.WithExecOutputLimit(ctx, SpoolMaxOutput), fence, cmd, stdin)
}

func (e SpoolExec) WritePrivateFile(ctx context.Context, fence ports.HostFence, path string, data []byte, mode fs.FileMode) error {
	return e.Inner.WritePrivateFile(ctx, fence, path, data, mode)
}

func (e SpoolExec) ReadFile(ctx context.Context, fence ports.HostFence, path string, maxBytes int64) ([]byte, error) {
	return e.Inner.ReadFile(ctx, fence, path, maxBytes)
}

func (b *Base) SpoolDeps(process spoolreplay.Processor, wake func()) spoolreplay.Deps {
	return spoolreplay.Deps{
		DB:       b.Store,
		FS:       b.RT.LocalFS,
		Exec:     SpoolExec{Inner: b.RT.HostExec},
		Hosts:    SpoolHosts{B: b},
		Locks:    b.RT.BotLock,
		Clock:    b.RT.Clock,
		Bg:       b.RT.BgTasks,
		Process:  process,
		Wake:     wake,
		DataDir:  b.DataDir,
		Instance: b.Instance,
	}
}
