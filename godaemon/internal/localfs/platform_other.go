//go:build !unix && !windows

package localfs

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func mkdirAllPlatform(path string, perm fs.FileMode) error {
	return os.MkdirAll(path, perm.Perm())
}

func resolvePath(path string) (string, error) { return filepath.EvalSymlinks(path) }

func EnsureDataDir(path string) error {
	return os.MkdirAll(path, 0o700)
}

func writeAtomicPlatform(context.Context, string, []byte, fs.FileMode, func() error) error {
	return ports.NewPortError(ports.PortUnavailable, "unsupported platform: atomic private write")
}
