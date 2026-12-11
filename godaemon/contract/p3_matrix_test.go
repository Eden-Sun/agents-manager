package contract

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const pendingFixture = "fixtures/p3_pending.tsv"

var ticketShape = regexp.MustCompile(`^(P3-[0-9a-z-]+ #[0-9]+|unassigned|rust-405|go-404|go-webui)$`)

type pendingRoute struct{ ticket, note string }

func loadPending(t *testing.T) map[string]pendingRoute {
	t.Helper()
	raw, err := os.ReadFile(pendingFixture)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]pendingRoute{}
	for i, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n")[1:] {
		f := strings.Split(line, "\t")
		if len(f) != 4 {
			t.Fatalf("%s line %d: want 4 tab-separated fields, got %q", pendingFixture, i+2, line)
		}
		key := f[0] + " " + f[1]
		if _, dup := out[key]; dup {
			t.Fatalf("%s lists %s twice", pendingFixture, key)
		}
		if !ticketShape.MatchString(f[2]) {
			t.Errorf("%s: %s has ticket %q; use \"P3-xx #n\", unassigned, rust-405, go-404 or go-webui", pendingFixture, key, f[2])
		}
		if f[2] == "unassigned" && strings.TrimSpace(f[3]) == "" {
			t.Errorf("%s: unassigned %s needs a note saying where the logic lives", pendingFixture, key)
		}
		out[key] = pendingRoute{f[2], f[3]}
	}
	return out
}

func botRows(t *testing.T) []Case {
	t.Helper()
	cases, err := LoadCases(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var out []Case
	for _, c := range cases {
		if c.Principal == "bot" {
			out = append(out, c)
		}
	}
	return out
}

func TestP3PendingListCoversEveryUnportedRoute(t *testing.T) {
	pending := loadPending(t)
	owned := goOwnedRoutes()
	ownedPaths := map[string]bool{}
	for k := range owned {
		ownedPaths[strings.SplitN(k, " ", 2)[1]] = true
	}
	listed := map[string]bool{}
	tickets := map[string]int{}
	ported := 0
	for _, c := range botRows(t) {
		key := c.Method + " " + c.Path
		listed[key] = true
		p, isPending := pending[key]
		if owned[routeKey(c.Method, c.Path)] {
			ported++
			if isPending {
				t.Errorf("%s is served by Go now; drop it from %s", key, pendingFixture)
			}
			continue
		}
		if !isPending {
			t.Errorf("%s is not served by Go and not in %s; list it with the ticket that ports it", key, pendingFixture)
			continue
		}
		tickets[p.ticket]++
		switch p.ticket {
		case "rust-405":
			if !ownedPaths[strings.SplitN(routeKey(c.Method, c.Path), " ", 2)[1]] {
				t.Errorf("%s is marked rust-405 but Go serves no method on that path", key)
			}
		case "go-404":
			if !strings.HasPrefix(c.Path, "/internal/") {
				t.Errorf("%s is marked go-404 but is not under /internal/", key)
			}
		case "go-webui":
			if key != "GET /" {
				t.Errorf("%s is marked go-webui but only GET / is the embedded UI", key)
			}
		}
	}
	for key := range pending {
		if !listed[key] {
			t.Errorf("%s lists %s, which is not in the scope matrix", pendingFixture, key)
		}
	}
	names := make([]string, 0, len(tickets))
	for name := range tickets {
		names = append(names, name)
	}
	sort.Strings(names)
	summary := make([]string, 0, len(names))
	for _, name := range names {
		summary = append(summary, fmt.Sprintf("%s=%d", name, tickets[name]))
	}
	t.Logf("%d routes: Go %d, pending %d (%s)", len(listed), ported, len(listed)-ported, strings.Join(summary, ", "))
}

func TestP3SharePortalSSEIsStillPending(t *testing.T) {
	for _, p := range routes.Patterns() {
		if strings.Contains(p, " /s/") {
			t.Errorf("Go now serves %s: add the share portal (GET /s/{token}/api/events SSE) to the P3 matrix before wiring it", p)
		}
	}
}

func TestP3GroupsComeFromTheRouteRegistry(t *testing.T) {
	groups := deps.RegisteredGroups()
	for _, want := range []string{"lineage", "drafts", "prefs", "readmarks", "ledger", "outbox", "misc", "rewind", "schedules"} {
		if !slices.Contains(groups, want) {
			t.Errorf("registered groups %v lack %s", groups, want)
		}
	}
	src, err := os.ReadFile("p3_matrix_linux_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "var p3Groups = deps.RegisteredGroups()") {
		t.Error("the P3 matrix must enable every registered group, not a hand-written list")
	}
}
