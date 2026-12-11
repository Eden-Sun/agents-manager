package extaccess

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestExternalAccessMigrationDistinguishesOldInstallationsFromFirstLaunch(t *testing.T) {
	direct := "/usr/local/bin/agents-managerd"
	bundle := "/Applications/AG Man.app/Contents/MacOS/agents-managerd"
	for _, c := range []struct {
		existing, windows bool
		exe               string
		want              bool
	}{
		{false, false, direct, false},
		{false, false, bundle, false},
		{false, true, direct, false},
		{true, false, direct, true},
		{true, false, bundle, false},
		{true, true, direct, false},
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		body := ""
		if c.existing {
			body = "[server]\nlisten = \"0.0.0.0:7788\"\n"
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		store, err := config.OpenShadowStore(ctx, path, localfs.New())
		if err != nil {
			t.Fatal(err)
		}
		if got, err := InitializeConfig(ctx, store, c.existing, c.windows, c.exe); err != nil || got != c.want {
			t.Fatalf("%+v: %v %v", c, got, err)
		}
		if got, err := InitializeConfig(ctx, store, true, !c.windows, direct); err != nil || got != c.want {
			t.Fatalf("%+v second call: %v %v", c, got, err)
		}
		reopened, err := config.OpenShadowStore(ctx, path, localfs.New())
		if err != nil {
			t.Fatal(err)
		}
		cfg, _ := reopened.Get()
		if cfg.Server.ExternalAccess == nil || *cfg.Server.ExternalAccess != c.want {
			t.Fatalf("%+v: reopened %v", c, cfg.Server.ExternalAccess)
		}
	}
}

func TestInAppBundleAndManagementAddress(t *testing.T) {
	for exe, want := range map[string]bool{
		"/Applications/AG Man.app/Contents/MacOS/agents-managerd": true,
		"/Applications/.app/Contents/MacOS/agents-managerd":       false,
		"/Applications/AG Man/Contents/MacOS/agents-managerd":     false,
		"/Applications/AG Man.app/Contents/bin/agents-managerd":   false,
		"/usr/local/bin/agents-managerd":                          false,
	} {
		if InAppBundle(exe) != want {
			t.Errorf("%s", exe)
		}
	}
	if ManagementAddress(7788).String() != "127.0.0.1:7788" {
		t.Fatal(ManagementAddress(7788))
	}
}

func TestAddressFilterDropsLoopbackUnspecifiedMulticastLinkLocalAndMapped(t *testing.T) {
	for raw, want := range map[string]bool{
		"192.168.1.5": true, "10.0.0.1": true, "2001:db8::1": true, "fd00::1": true,
		"127.0.0.1": false, "::1": false, "0.0.0.0": false, "::": false,
		"224.0.0.1": false, "ff02::1": false, "fe80::1": false,
	} {
		_, ok := keep(parseIP(raw))
		if ok != want {
			t.Errorf("%s = %v, want %v", raw, ok, want)
		}
	}
}

func parseIP(s string) net.IP {
	return net.ParseIP(s)
}
