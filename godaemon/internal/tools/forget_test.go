package tools

import "testing"

func TestForgetDropsOnlyThatHost(t *testing.T) {
	c := NewCache()
	c.hosts["gpu"] = &HostTools{CheckedAt: "t1"}
	c.hosts["cpu"] = &HostTools{CheckedAt: "t2"}
	c.Forget("gpu")
	if _, ok := c.Snapshot("gpu"); ok {
		t.Fatal("gpu must be forgotten")
	}
	if ht, ok := c.Snapshot("cpu"); !ok || ht.CheckedAt != "t2" {
		t.Fatalf("other hosts stay: %+v %v", ht, ok)
	}
}
