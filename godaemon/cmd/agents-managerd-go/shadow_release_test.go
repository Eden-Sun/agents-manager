package main

import (
	"slices"
	"strings"
	"testing"
)

func TestAShadowAssemblyLeavesNoRuntimeForP2Routes(t *testing.T) {
	t.Run("assemble and finish", func(t *testing.T) {
		shadowCore(t, nil)
	})
	do, names := p2Setup(t)
	for _, group := range names {
		for _, route := range p2Groups[group] {
			if !slices.Contains(p2NeedsRuntime, route) || !strings.HasPrefix(route, "GET ") {
				continue
			}
			if code, seen := do(group, route, p2Token); !forwardedOnly(route, code, seen) {
				t.Errorf("%s after a finished shadow assembly must go to Rust untouched, got %d %v", route, code, seen)
			}
		}
	}
}
