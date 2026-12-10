package tools

import "testing"

func TestHerdrCLIIsOnlyWrittenForAKnownHostAndACurrentFenceLikeRust(t *testing.T) {
	c := NewCache()
	v := "herdr 0.9.1"
	if !c.SetHerdrCLI("gpu", &v, func() bool { return true }) {
		t.Fatal("a current fence on an undetected host is not superseded")
	}
	if c.HerdrCLI("gpu") != nil {
		t.Fatal("undetected host must not grow an entry")
	}
	c.hosts["gpu"] = &HostTools{}
	if c.SetHerdrCLI("gpu", &v, func() bool { return false }) {
		t.Fatal("stale fence must be discarded")
	}
	if c.HerdrCLI("gpu") != nil {
		t.Fatal("stale write leaked")
	}
	if !c.SetHerdrCLI("gpu", &v, func() bool { return true }) || *c.HerdrCLI("gpu") != v {
		t.Fatal("current fence must write")
	}
	got := c.HerdrCLI("gpu")
	*got = "mutated"
	if *c.HerdrCLI("gpu") != v {
		t.Fatal("HerdrCLI must return a copy")
	}
	if !c.SetHerdrCLI("gpu", nil, func() bool { return true }) || c.HerdrCLI("gpu") != nil {
		t.Fatal("nil clears it")
	}
}
