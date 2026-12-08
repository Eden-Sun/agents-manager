package contract

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

var p2Routes = map[string]string{
	"POST /api/projects/{id}/lineage":                          "lineage",
	"POST /api/projects/{id}/lineage/advance":                  "lineage",
	"POST /api/projects/{id}/lineage/retire":                   "lineage",
	"POST /api/projects/{id}/lineage/claim":                    "lineage",
	"PATCH /api/projects/{id}/lineage/claim/{claim_id}":        "lineage",
	"POST /api/projects/{id}/lineage/claim/{claim_id}/abandon": "lineage",
	"PUT /api/drafts/{key}":                                    "drafts",
	"PUT /api/identities/{name}/disabled":                      "prefs",
	"PUT /api/identities/{name}/agy-kickstart":                 "prefs",
	"PUT /api/kinds/{kind}/disabled":                           "prefs",
	"POST /api/bots/{id}/read":                                 "readmarks",
	"GET /api/projects/{id}/ledger":                            "ledger",
	"POST /api/projects/{id}/ledger":                           "ledger",
	"PATCH /api/projects/{id}/ledger/{item_id}":                "ledger",
	"GET /api/bots/{id}/outbox":                                "outbox",
	"GET /api/bots/{id}/outbox/file":                           "outbox",
	"DELETE /api/bots/{id}/outbox/file":                        "outbox",
	"GET /api/bots/{id}/local-image":                           "outbox",
	"PUT /api/model-mode":                                      "misc",
	"GET /api/fs/dirs":                                         "misc",
	"POST /api/fs/dirs":                                        "misc",
	"GET /api/attachments/{id}":                                "misc",
}

func matrixRequests(t *testing.T) []Case {
	t.Helper()
	cases, err := LoadCases(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var out []Case
	listed := map[string]bool{}
	for _, c := range cases {
		out = append(out, c)
		if c.Principal != "bot" {
			continue
		}
		key := c.Method + " " + c.Path
		listed[key] = true
		for _, principal := range []string{"child", "none"} {
			other := c
			other.Principal, other.Expect = principal, ""
			out = append(out, other)
		}
		if p2Routes[key] != "" && c.Method != http.MethodGet {
			user := c
			user.Principal, user.Expect = "user", ""
			out = append(out, user)
		}
	}
	for route := range p2Routes {
		if !listed[route] {
			t.Errorf("P2 route %s is missing from the scope matrix", route)
		}
	}
	return out
}

func TestP2ScopeMatrixAgreesWithRust(t *testing.T) {
	b := p2Bins(t)
	for _, mode := range []struct {
		name   string
		groups []string
	}{{"groups-on", allP2Groups}, {"groups-off", nil}} {
		t.Run(mode.name, func(t *testing.T) {
			direct := startRust(t, b)
			behind := startRust(t, b)
			front, rec := startGo(t, b, behind, mode.groups)
			for principal, status := range map[string]int{"child": http.StatusOK, "bot": http.StatusOK, "user": http.StatusOK, "none": http.StatusUnauthorized} {
				probe := Case{Method: http.MethodGet, Principal: principal, Target: "/api/state"}
				if want, got := send(t, direct, probe), send(t, front, probe); want.status != status && principal != "bot" || got.status != want.status {
					t.Fatalf("%s credentials are not wired: Rust %s, Go %s", principal, denial(want), denial(got))
				}
			}
			counts := map[string]int{}
			var p2Total, p2Forwarded, forwarded int
			requests := matrixRequests(t)
			for _, c := range requests {
				want := send(t, direct, c)
				rec.take()
				got := send(t, front, c)
				seen := rec.take()
				counts[c.Principal]++
				name := c.Principal + " " + c.Method + " " + c.Path
				sent := slices.ContainsFunc(seen, func(s string) bool {
					return strings.HasPrefix(s, c.Method+" ") && s != "GET /api/healthz" || c.Path == "/api/healthz" && s == "GET /api/healthz"
				})
				if sent {
					forwarded++
				}
				if p2Routes[c.Method+" "+c.Path] != "" {
					p2Total++
					if sent {
						p2Forwarded++
					} else if mode.groups == nil {
						t.Errorf("%s: groups are off but Go answered it itself (%s)", name, denial(got))
					}
				}
				if strings.HasPrefix(c.Path, "/internal/") {
					if got.status != http.StatusNotFound || len(seen) != 0 || want.status != http.StatusForbidden {
						t.Errorf("%s: the Go entry must answer 404 without forwarding (Rust %s, Go %s, upstream %v)", name, denial(want), denial(got), seen)
					}
					continue
				}
				if c.Path != "/" && denial(want) != denial(got) {
					t.Errorf("%s: Rust %s, Go %s", name, denial(want), denial(got))
				}
				if c.Expect != "" {
					for side, r := range map[string]reply{"Rust": want, "Go": got} {
						if ok, err := Matches(c.Expect, r.status, string(r.body)); err != nil || !ok {
							t.Errorf("%s: %s breaks the %s rule with %s %v", name, side, c.Expect, denial(r), err)
						}
					}
				}
			}
			t.Logf("%d requests %v; forwarded to Rust %d; P2 route requests %d, forwarded %d", len(requests), counts, forwarded, p2Total, p2Forwarded)
		})
	}
}
