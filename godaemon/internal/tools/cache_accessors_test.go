package tools

import (
	"slices"
	"testing"
)

func TestCacheAccessorsReadAndWriteOnlyCachedHosts(t *testing.T) {
	t.Parallel()
	c := NewCache()
	if ids, ok := c.ShellIdentities("gpu"); ok || ids != nil {
		t.Fatal("an uncached host has no shell identities")
	}
	if c.HerdrCLI("gpu") != nil {
		t.Fatal("an uncached host has no CLI version")
	}
	v := "herdr 0.9.1"
	if !c.SetHerdrCLI("gpu", &v, func() bool { return true }) || c.HerdrCLI("gpu") != nil {
		t.Fatal("a current probe of an uncached host is accepted but creates no entry")
	}
	c.hosts["gpu"] = &HostTools{ShellIdentities: []Identity{{Name: "cc1", Kind: "claude"}}}
	ids, ok := c.ShellIdentities("gpu")
	if !ok || len(ids) != 1 || ids[0].Name != "cc1" {
		t.Fatal(ids, ok)
	}
	ids[0].Name = "changed"
	if again, _ := c.ShellIdentities("gpu"); !slices.Equal(identityNames(again), []string{"cc1"}) {
		t.Fatal("the caller gets a copy")
	}
	if c.SetHerdrCLI("gpu", &v, func() bool { return false }) || c.HerdrCLI("gpu") != nil {
		t.Fatal("a superseded probe is discarded")
	}
	if !c.SetHerdrCLI("gpu", &v, func() bool { return true }) || c.HerdrCLI("gpu") == nil || *c.HerdrCLI("gpu") != v {
		t.Fatal("a current probe is stored")
	}
}

func identityNames(list []Identity) []string {
	out := []string{}
	for _, i := range list {
		out = append(out, i.Name)
	}
	return out
}
