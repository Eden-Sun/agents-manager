package tools

import "testing"

func TestIdentityKnownReadsTheHostsDetectedIdentities(t *testing.T) {
	c := NewCache()
	if c.IdentityKnown("m4p", "cc1") {
		t.Fatal("unknown host")
	}
	c.hosts["m4p"] = &HostTools{Identities: map[string]IdentityInfo{"cc1": {}}}
	if !c.IdentityKnown("m4p", "cc1") || c.IdentityKnown("m4p", "cc2") || c.IdentityKnown("local", "cc1") {
		t.Fatal("only m4p/cc1 is known")
	}
}
