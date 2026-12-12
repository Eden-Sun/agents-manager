package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
)

func TestShadowReplayDefaultGroupsEnableMiscWritesAndShare(t *testing.T) {
	groups := strings.Split(shadow.DefaultP2Groups, ",")
	registered := deps.RegisteredGroups()
	for _, g := range []string{"misc-writes", "share"} {
		if !slices.Contains(groups, g) {
			t.Errorf("default P2 groups %q lack %s", shadow.DefaultP2Groups, g)
		}
		if !slices.Contains(registered, g) {
			t.Errorf("shadow-replay binary registers no route for group %s", g)
		}
	}
}
