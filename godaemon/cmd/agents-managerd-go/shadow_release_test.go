package main

import (
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestAShadowAssemblyLeavesNoRuntimeForGroupedRoutes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("remote Cargo answers unsupported_on_windows on Windows (WP7a)")
	}
	t.Run("assemble and finish", func(t *testing.T) {
		shadowCore(t, nil)
	})
	do, names := routeSetup(t)
	for _, group := range names {
		for _, route := range routeGroups[group] {
			if !slices.Contains(routesNeedingRuntime, route) || !strings.HasPrefix(route, "GET ") {
				continue
			}
			if code, seen := do(route, routeToken); !forwardedOnly(route, code, seen) {
				t.Errorf("%s after a finished shadow assembly must go to Rust untouched, got %d %v", route, code, seen)
			}
		}
	}
}
