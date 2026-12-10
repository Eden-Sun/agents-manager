package tools

import "testing"

func TestSnapshotHandsOutACopyOfTheCachedHost(t *testing.T) {
	c := NewCache()
	if _, ok := c.Snapshot("m4p"); ok {
		t.Fatal("an undetected host has no snapshot")
	}
	c.hosts["m4p"] = &HostTools{
		Tools:           map[string]ToolInfo{"claude": {Installed: true}},
		Identities:      map[string]IdentityInfo{"cc1": {Name: "cc1", Kind: "claude"}},
		ShellIdentities: []Identity{{Name: "cc2"}},
		CheckedAt:       "2026-12-10T00:00:00.000Z",
	}
	got, ok := c.Snapshot("m4p")
	if !ok || got.CheckedAt != "2026-12-10T00:00:00.000Z" || !got.Tools["claude"].Installed || got.Identities["cc1"].Kind != "claude" || got.ShellIdentities[0].Name != "cc2" {
		t.Fatalf("snapshot = %+v", got)
	}
	got.Tools["claude"] = ToolInfo{}
	got.Identities["cc1"] = IdentityInfo{}
	got.ShellIdentities[0].Name = "mutated"
	again, _ := c.Snapshot("m4p")
	if !again.Tools["claude"].Installed || again.Identities["cc1"].Kind != "claude" || again.ShellIdentities[0].Name != "cc2" {
		t.Fatalf("callers must not reach into the cache: %+v", again)
	}
}
