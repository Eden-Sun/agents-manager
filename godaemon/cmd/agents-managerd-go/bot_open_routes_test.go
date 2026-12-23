package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func TestEveryBotReachableRouteHasATableVerdict(t *testing.T) {
	newLiveAuthzFixture(t)
	var open []string
	for _, r := range deps.RouteTable() {
		if base := r.Access &^ deps.LiveService; base != deps.UserAndBot && base != deps.UserBotAndService {
			continue
		}
		if auth.BotRoutePolicy(r.Method, r.Pattern) != "" || auth.IsAgmGatedPattern(r.Pattern) {
			continue
		}
		open = append(open, r.Method+" "+r.Pattern)
	}
	slices.Sort(open)
	if len(open) > 0 {
		t.Errorf("these routes accept a bot and have no verdict; give each one a row in internal/auth/policy_table.go:\n%s", strings.Join(open, "\n"))
	}
}
