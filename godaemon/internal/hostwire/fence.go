package hostwire

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type Fence struct {
	fence ports.HostFence
	epoch int64
	has   bool
}

var _ hosts.Fence = Fence{}

func FenceOf(auth *hostauth.Manager, fence ports.HostFence) Fence {
	f := Fence{fence: fence}
	if fence.HostID == hosts.LocalHost || auth == nil {
		return f
	}
	if entry, ok := auth.Resolve(fence.HostID); ok && entry.Generation == fence.Generation {
		f.epoch, f.has = hosts.TargetEpoch(entry.Cfg), true
	}
	return f
}

func (f Fence) Generation() uint64 { return f.fence.Generation }

func (f Fence) TargetEpoch() (int64, bool) { return f.epoch, f.has }

func (f Fence) Port() ports.HostFence { return f.fence }

var _ mgr.ToolCache = (*tools.Cache)(nil)
