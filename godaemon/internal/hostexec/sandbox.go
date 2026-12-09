//go:build !linux

package hostexec

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (p *Port) ExecSandboxed(ctx context.Context, spec ports.SandboxSpec) (ports.ExecResult, error) {
	if err := spec.Validate(); err != nil {
		return ports.ExecResult{}, err
	}
	return ports.ExecResult{}, ports.NewPortError(ports.PortUnavailable, "bash isolation unsupported on this platform")
}
