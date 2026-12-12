package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func TestEveryRegisteredGetFollowsTheReadRoutesList(t *testing.T) {
	var gets []string
	for _, p := range routes.Patterns() {
		method, pattern, _ := strings.Cut(p, " ")
		if method != http.MethodGet || pattern == "/ws" || pattern == "/api/healthz" || pattern == "/healthz" {
			continue
		}
		gets = append(gets, pattern)
	}
	if len(gets) == 0 {
		t.Fatal("the route registry produced no GET patterns")
	}

	t.Setenv(deps.P2GroupsEnv, strings.Join(deps.RegisteredGroups(), ","))
	for _, pattern := range gets {
		t.Setenv(deps.ReadRoutesEnv, pattern)
		if !deps.ServedByGo(http.MethodGet, pattern) {
			t.Errorf("listed %s is not served by Go", pattern)
		}
		t.Setenv(deps.ReadRoutesEnv, "")
		if deps.ServedByGo(http.MethodGet, pattern) {
			t.Errorf("unlisted %s is served by Go", pattern)
		}
		if pattern != "/api/state" {
			t.Setenv(deps.ReadRoutesEnv, "/api/state")
			if deps.ServedByGo(http.MethodGet, pattern) {
				t.Errorf("%s is served by Go under another route's listing", pattern)
			}
		}
	}
}
