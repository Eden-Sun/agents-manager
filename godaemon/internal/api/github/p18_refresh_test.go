package github

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestGitHubIssuesRefreshBypassesTheCachedListAndOnlyThatRepo(t *testing.T) {
	h, exec := p18Routes(t,
		p18Origin(),
		p18Call{p18List("parent"), ports.ExecResult{Stdout: `[{"number":3,"title":"Cached issue","body":"b"}]`}},
		p18Call{p18List("parent"), ports.ExecResult{Stdout: `[{"number":4,"title":"Refreshed issue","body":"b"}]`}},
	)
	for _, tc := range []struct {
		query, title string
		calls        int
	}{
		{"", "Cached issue", 2},
		{"", "Cached issue", 2},
		{"?refresh=1", "Refreshed issue", 3},
		{"", "Refreshed issue", 3},
	} {
		var got struct {
			Issues []struct {
				Number int
				Title  string
			}
		}
		p18Get(t, h, p18Base+tc.query, 200, &got)
		if len(got.Issues) != 1 || got.Issues[0].Title != tc.title || exec.next != tc.calls {
			t.Fatalf("%q: issues = %+v, exec calls = %d; want %q after %d calls", tc.query, got.Issues, exec.next, tc.title, tc.calls)
		}
	}
}
