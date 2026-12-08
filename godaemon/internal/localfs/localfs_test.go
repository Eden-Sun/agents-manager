package localfs

import (
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

var _ ports.LocalFS = (*FS)(nil)

func TestOSFSConformance(t *testing.T) {
	portstest.RunLocalFSConformance(t, func(t *testing.T) portstest.LocalFSFixture {
		return portstest.LocalFSFixture{FS: New(), Root: t.TempDir(), Symlink: symlinkOS}
	})
}

func TestOSFSIsLiveMode(t *testing.T) {
	if New().PortMode() != ports.ModeLive {
		t.Fatal("os-backed FS must report live mode")
	}
}

func symlinkOS(target, link string) error {
	return os.Symlink(target, link)
}
