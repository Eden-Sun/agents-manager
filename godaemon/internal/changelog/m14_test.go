package changelog

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

func TestAChangelogExpiresSixHoursAfterSuccessEvenWhenFailuresAreRecent(t *testing.T) {
	s, h, c := contractService(t)
	fetch := func(want string) {
		t.Helper()
		got, err := s.Fetch(t.Context(), "herdr")
		settle(s)
		if got != want || (err != nil) != (want == "") {
			t.Fatalf("got %q, %v, want %q", got, err, want)
		}
	}
	fetch("")
	h.routes[herdrURL] = contractResponse{status: 200, body: "old"}
	fetch("old")
	delete(h.routes, herdrURL)
	c.now = c.now.Add(6 * time.Hour)
	fetch("old")
	c.now = c.now.Add(time.Second)
	fetch("")
	h.routes[herdrURL] = contractResponse{status: 200, body: "new"}
	fetch("new")
	delete(h.routes, herdrURL)
	c.now = c.now.Add(600 * time.Second)
	for range 4 {
		fetch("new")
	}
	fetch("")
	if len(h.calls) != 10 || len(c.waits) != 0 {
		t.Fatalf("calls %v, waits %v", h.calls, c.waits)
	}
}

func TestAgyFallsBackToTheExactReleaseWithoutFollowingMarkdownLinks(t *testing.T) {
	const releases = "https://api.github.com/repos/google-antigravity/antigravity-cli/releases?per_page=30"
	for md, calls := range map[string]struct{ first, again, missing []string }{
		"## 1.4.9\n- older only":                     {first: []string{agyURL, releases}, again: []string{agyURL}, missing: []string{agyURL, releases}},
		"# Release version 1.5.0\n- changed heading": {first: []string{agyURL, releases, releases}, again: []string{agyURL, releases}, missing: []string{agyURL, releases, releases}},
	} {
		s, h, _ := contractService(t)
		h.routes[agyURL] = contractResponse{status: 200, body: md}
		h.routes[releases] = contractResponse{status: 200, body: `[{"tag_name":"v1.5.0","body":"## Features\n- [New long release](https://example.invalid/)","draft":false,"prerelease":false}]`}
		got := s.Lookup(t.Context(), "local", "agy", "1.4.8", "1.5.0")
		if !got.Found || len(got.Sections) != 1 || got.Sections[0].Version != "1.5.0" || !strings.Contains(got.Sections[0].Body, "New long release") || !slices.Equal(h.calls, calls.first) {
			t.Fatalf("%+v calls %v", got, h.calls)
		}
		before := len(h.calls)
		again := s.Lookup(t.Context(), "local", "agy", "1.4.8", "1.5.0")
		if !again.Found || !slices.Equal(h.calls[before:], calls.again) {
			t.Fatalf("%+v calls %v", again, h.calls)
		}
		before = len(h.calls)
		missing := s.Lookup(t.Context(), "local", "agy", "", "1.5.1")
		if missing.Found || missing.Error == nil || !strings.Contains(*missing.Error, "GitHub Releases 裡沒有 1.5.1 這一版的段落") || !slices.Equal(h.calls[before:], calls.missing) {
			t.Fatalf("%+v calls %v", missing, h.calls)
		}
	}
}

type transientFeed struct{ *contractHTTP }

func (h transientFeed) RoundTrip(r *http.Request) (*http.Response, error) {
	if len(h.calls) == 1 {
		h.routes[agyURL] = contractResponse{status: 200, body: "## 1.5.0\n- recovered"}
	}
	return h.contractHTTP.RoundTrip(r)
}

func TestARecoveredAgyFeedDoesNotNeedReleasesAfterOneRetry(t *testing.T) {
	s, h, c := contractService(t)
	s.http = transientFeed{h}
	h.routes[agyURL] = contractResponse{status: 503}
	got := s.Lookup(t.Context(), "local", "agy", "", "1.5.0")
	if !got.Found || !slices.Equal(h.calls, []string{agyURL, agyURL}) || !slices.Equal(c.waits, []time.Duration{500 * time.Millisecond}) {
		t.Fatalf("%+v calls %v waits %v", got, h.calls, c.waits)
	}
}

func TestGrokRejectsOversizedDeclaredAndStreamedPointersBeforeFetchingMarkdown(t *testing.T) {
	for _, r := range []contractResponse{{status: 200, length: 257, body: "1.0.67"}, {status: 200, length: -1, body: "1.0.67" + strings.Repeat(" ", 251)}} {
		s, h, _ := contractService(t)
		h.routes[upstreamupdate.GrokStableURL] = r
		got := s.Lookup(t.Context(), "local", "grok", "", "1.0.67")
		if got.Error == nil || !strings.Contains(*got.Error, "超過 256") || !slices.Equal(h.calls, []string{upstreamupdate.GrokStableURL}) {
			t.Fatalf("%+v calls %v", got, h.calls)
		}
	}
}

func TestGrokLinksTheStableDocumentEvenWhenLookingUpAnOlderRelease(t *testing.T) {
	const stable = "https://storage.googleapis.com/grok-build-public-artifacts/cli/stable"
	const doc = "https://storage.googleapis.com/grok-build-public-artifacts/cli/changelogs/1.0.67.external.md"
	s, h, _ := contractService(t)
	h.routes[stable] = contractResponse{status: 200, body: "1.0.67\n"}
	h.routes[doc] = contractResponse{status: 200, body: "# 1.0.67\n- newest\n# 1.0.66\n- requested\n"}
	got := s.Lookup(t.Context(), "local", "grok", "", "1.0.66")
	if !got.Found || got.SourceURL != doc || len(got.Sections) != 1 || got.Sections[0].Version != "1.0.66" || got.Sections[0].Body != "- requested" || !slices.Equal(h.calls, []string{stable, doc}) {
		t.Fatalf("%+v calls %v", got, h.calls)
	}
}
