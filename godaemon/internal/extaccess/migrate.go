package extaccess

import (
	"context"
	"net/netip"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func InitializeConfig(ctx context.Context, store *config.Store, existing, windows bool, exe string) (bool, error) {
	cfg, err := store.Get()
	if err != nil {
		return false, err
	}
	if v := cfg.Server.ExternalAccess; v != nil {
		return *v, nil
	}
	var out bool
	err = store.Update(ctx, func(c *config.Config) error {
		if c.Server.ExternalAccess == nil {
			v := existing && !windows && !InAppBundle(exe)
			c.Server.ExternalAccess = &v
		}
		out = *c.Server.ExternalAccess
		return nil
	})
	return out, err
}

func InAppBundle(exe string) bool {
	parent := filepath.Dir(exe)
	contents := filepath.Dir(parent)
	bundle := filepath.Base(filepath.Dir(contents))
	return filepath.Base(parent) == "MacOS" && filepath.Base(contents) == "Contents" &&
		filepath.Ext(bundle) == ".app" && bundle != ".app"
}

func ManagementAddress(port uint16) netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), port)
}
