package tools

import (
	"testing"
)

func TestQuotaIdentitiesReadTheConfigAndTheDetectedShellNames(t *testing.T) {
	cache := NewCache()
	cfg := []Identity{
		{Name: "cx1", Kind: "codex", Host: "mac_builder", Env: map[string]string{"CODEX_HOME": "/h/cx1"}},
		{Name: "cc9", Kind: "claude", Host: "other"},
	}
	ids := QuotaIdentities{Cache: cache, Config: func() []Identity { return cfg }}

	if ids.HostToolsDetected("mac_builder") {
		t.Fatal("no tools cached yet: host must not count as detected")
	}
	if got, ok := ids.IdentityForHost("mac_builder", "cx1"); !ok || got.Kind != "codex" || got.Env["CODEX_HOME"] != "/h/cx1" {
		t.Fatalf("config identity = %+v, %v", got, ok)
	}
	if _, ok := ids.IdentityForHost("mac_builder", "cc9"); ok {
		t.Fatal("identity bound to another host must not resolve here")
	}

	cache.hosts["mac_builder"] = &HostTools{ShellIdentities: []Identity{{Name: "cc3", Kind: "claude"}}}
	if !ids.HostToolsDetected("mac_builder") {
		t.Fatal("cached host must count as detected")
	}
	if got, ok := ids.IdentityForHost("mac_builder", "cc3"); !ok || got.Kind != "claude" {
		t.Fatalf("shell identity = %+v, %v", got, ok)
	}
}
