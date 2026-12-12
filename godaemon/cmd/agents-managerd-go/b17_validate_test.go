package main

import (
	"maps"
	"strings"
	"testing"
)

func TestValidateDistinguishesMissingAndNonexistentPendingPortEntries(t *testing.T) {
	c := shadowCore(t, nil)
	saved := pendingPorts
	pendingPorts = maps.Clone(saved)
	t.Cleanup(func() { pendingPorts = saved })
	for _, mode := range []string{"extra", "missing"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "extra" {
				pendingPorts["NoSuchPort"] = "test pending port"
				defer delete(pendingPorts, "NoSuchPort")
				err := c.validate()
				if err == nil || !strings.Contains(err.Error(), "pendingPorts 登記了不存在的欄位 NoSuchPort") {
					t.Fatalf("unexpected validation result: %v", err)
				}
				return
			}
			before := c.rt.HostExec
			c.rt.HostExec = nil
			defer func() { c.rt.HostExec = before }()
			pendingPorts["HostExec"] = "test intentionally pending port"
			if err := c.validate(); err != nil {
				t.Fatalf("the matching pending entry must cover the missing port: %v", err)
			}
			delete(pendingPorts, "HostExec")
			err := c.validate()
			if err == nil || !strings.Contains(err.Error(), "rt.HostExec 是 nil，也沒登記在 pendingPorts") {
				t.Fatalf("unexpected validation result: %v", err)
			}
		})
	}
}
