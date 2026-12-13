package github

import (
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestGitHubIssueQueriesAreReadLikeAxumInsteadOfLeftToTheUpstream(t *testing.T) {
	h, _ := p18Routes(t,
		p18Origin(),
		p18Call{"gh issue list --repo 'fixture-owner/parent' --state closed --limit 5" + p18Fields, ports.ExecResult{Stdout: `[]`}},
	)
	var listed struct{ Issues []any }
	p18Get(t, h, p18Base+"?state=closed&limit=%2B5&x=%zz&x=%ff&y=1&y=2", http.StatusOK, &listed)
	for query, message := range map[string]string{
		"?state=open&state=closed": "Failed to deserialize query string: duplicate field `state`",
		"?limit=4294967296":        "Failed to deserialize query string: limit: number too large to fit in target type",
		"?limit=x":                 "Failed to deserialize query string: limit: invalid digit found in string",
	} {
		var got struct{ Error, Message string }
		p18Get(t, h, p18Base+query, http.StatusBadRequest, &got)
		if got.Error != "bad_request" || got.Message != message {
			t.Errorf("%s: got %+v, want %q", query, got, message)
		}
	}
	var bad struct{ Error, Message string }
	p18Get(t, h, "/api/projects/%ff/issues", http.StatusBadRequest, &bad)
	if bad.Message != "Invalid URL: Invalid UTF-8 in `id`" {
		t.Errorf("invalid id: %+v", bad)
	}
}
