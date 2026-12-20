//go:build !unix && !windows

package localfs

import (
	"context"
	"io"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func openAppendPrivate(string) (*os.File, error) {
	return nil, ports.NewPortError(ports.PortUnavailable, "unsupported_on_windows: private append needs an owner-only DACL")
}

func lockExclusive(context.Context, string) (io.Closer, error) {
	return nil, ports.NewPortError(ports.PortUnavailable, "unsupported_on_windows: spool directory lock")
}

func LockOpened(_ context.Context, f *os.File, _ string) (io.Closer, error) {
	_ = f.Close()
	return nil, ports.NewPortError(ports.PortUnavailable, "unsupported_on_windows: spool directory lock")
}
