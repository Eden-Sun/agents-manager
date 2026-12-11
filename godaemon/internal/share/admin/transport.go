package admin

import (
	"context"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const TimeoutExecDefault = 30 * time.Second

type SSHTransport struct {
	Port ports.HostExecPort
}

var _ Transport = SSHTransport{}

func (t SSHTransport) Exec(ctx context.Context, fence ports.HostFence, script string, stdin []byte, timeout time.Duration) ([]byte, error) {
	if t.Port == nil {
		return nil, errConnNotWired
	}
	if fence.HostID == hostexec.LocalHost {
		return nil, ports.NewPortError(ports.PortInvalidInput, "ssh exec called on the local host")
	}
	if timeout <= 0 {
		timeout = TimeoutExecDefault
	}
	ctx = ports.WithExecOutputLimit(ports.WithExecBudget(ctx, timeout), math.MaxInt64)
	res, err := t.Port.Exec(ctx, fence, script, stdin)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		why := res.Stderr
		if why == "" {
			why = "no stderr"
		}
		return nil, ports.NewPortError(ports.PortFailed, fmt.Sprintf("ssh %s failed (exit status: %d): %s", fence.HostID, res.ExitCode, why))
	}
	return []byte(res.Stdout), nil
}

func (t SSHTransport) Stream(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (io.ReadCloser, error) {
	if t.Port == nil {
		return nil, errConnNotWired
	}
	streamer, ok := t.Port.(interface {
		Stream(context.Context, ports.HostFence, string, []byte) (*hostexec.Stream, error)
	})
	if !ok {
		return nil, errConnNotWired
	}
	s, err := streamer.Stream(ctx, fence, script, stdin)
	if err != nil {
		return nil, err
	}
	return s, nil
}
