package contract

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func TestRoleMatrixCoversEveryGoRouteAndPrincipal(t *testing.T) {
	rows, err := LoadRoleRows(RoleFixture)
	if err != nil {
		t.Fatal(err)
	}
	byKey := make(map[string]RoleRow, len(rows))
	for _, r := range rows {
		byKey[r.Key()] = r
	}
	cases, err := LoadCases(fixture)
	if err != nil {
		t.Fatal(err)
	}
	reqs := RoleRequests(cases)
	if len(rows) != len(reqs) {
		t.Fatalf("role matrix has %d rows, want %d", len(rows), len(reqs))
	}
	covered := map[string]bool{}
	for _, req := range reqs {
		covered[routeKey(req.Method, req.Path)] = true
		if _, ok := byKey[req.Principal+" "+req.Method+" "+req.Target]; !ok {
			t.Errorf("missing %s %s %s in %s", req.Principal, req.Method, req.Target, RoleFixture)
		}
	}
	for _, p := range routes.Patterns() {
		method, path, _ := strings.Cut(p, " ")
		if (method == http.MethodGet && path == "/healthz") || path == "/ws" || path == "/api/hosts/{name}/shells/{pane_id}/stream" {
			continue
		}
		if !goOnlyRoutes[p] && !covered[routeKey(method, path)] {
			t.Errorf("Go route %s is not covered by %s", p, RoleFixture)
		}
	}
}
