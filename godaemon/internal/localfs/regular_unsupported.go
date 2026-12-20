//go:build !unix && !windows

package localfs

import (
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func openRegular(string) (*os.File, error) {
	return nil, ports.NewPortError(ports.PortUnavailable, "unsupported_on_windows: transcript open needs reparse-point and final-path checks")
}
