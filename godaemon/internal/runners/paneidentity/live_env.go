package paneidentity

import (
	"context"
	"math"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const processEnvTimeout = 10 * time.Second
const processEnvMaxBytes = 1 << 20

type LiveProcEnv struct {
	Hosts     Hosts
	Exec      ports.HostExecPort
	Connected func(host ports.HostID) bool
}

var _ ports.ProcEnv = LiveProcEnv{}

func (LiveProcEnv) PortMode() ports.Mode { return ports.ModeLive }

func (p LiveProcEnv) ReadEnv(ctx context.Context, host ports.HostID, pid int32) (map[string]string, bool, error) {
	if pid <= 0 {
		return nil, false, ports.NewPortError(ports.PortInvalidInput, "invalid process ID")
	}
	ctx, cancel := context.WithTimeout(ctx, processEnvTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if host != ports.ProbeSessionHost && (p.Connected == nil || !p.Connected(host)) {
		return nil, false, nil
	}
	fence, err := p.Hosts.Fence(ctx, host)
	if err != nil {
		return nil, false, processEnvError(ctx)
	}
	if fence == nil {
		return nil, false, nil
	}
	out, err := p.Exec.Exec(ports.WithExecOutputLimit(ctx, processEnvMaxBytes), *fence, PsCmd(int64(pid)), nil)
	if err != nil {
		return nil, false, processEnvError(ctx)
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if out.StdoutTruncated || len(out.Stdout) > processEnvMaxBytes {
		return nil, false, ports.NewPortError(ports.PortFailed, "process environment exceeded the output limit")
	}
	if out.ExitCode != 0 {
		return nil, false, nil
	}
	env := ParsePsEnv(out.Stdout)
	return env, len(env) > 0, nil
}

func processEnvError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ports.NewPortError(ports.PortUnavailable, "process environment is unavailable")
}

type RuntimeProcEnv struct{ Port ports.ProcEnv }

func (p RuntimeProcEnv) EnvOf(ctx context.Context, host string, pid int64) (map[string]string, bool) {
	if p.Port == nil || pid <= 0 || pid > math.MaxInt32 {
		return nil, false
	}
	env, ok, err := p.Port.ReadEnv(ctx, host, int32(pid))
	return env, ok && err == nil
}
