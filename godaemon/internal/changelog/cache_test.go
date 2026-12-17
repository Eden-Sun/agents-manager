package changelog

import (
	"context"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type gatedHTTP struct {
	*contractHTTP
	gate <-chan struct{}
}

func (g gatedHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	<-g.gate
	return g.contractHTTP.RoundTrip(r)
}

func fetchWithin(t *testing.T, s *Service, kind string) (string, error) {
	t.Helper()
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		text, err := s.Fetch(t.Context(), kind)
		done <- result{text, err}
	}()
	select {
	case r := <-done:
		return r.text, r.err
	case <-time.After(5 * time.Second):
		t.Fatalf("Fetch(%s) blocked", kind)
		return "", nil
	}
}

func TestCacheServesFromDiskAfterRestartWithoutHTTP(t *testing.T) {
	dir := t.TempDir()
	c := &contractClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	h := &contractHTTP{routes: map[string]contractResponse{agyURL: {status: 200, body: "## 1.0.0\n- first"}}}
	first := contractServiceAt(t, h, c, dir)
	if text, err := first.Fetch(t.Context(), "agy"); err != nil || !strings.Contains(text, "first") {
		t.Fatalf("seed %q %v", text, err)
	}
	info, err := os.Stat(filepath.Join(dir, "cache", "changelog", "agy.json"))
	if err != nil || info.Mode().Perm() != fs.FileMode(0o600) {
		t.Fatalf("cache file %v %v", info, err)
	}

	after := &contractHTTP{routes: map[string]contractResponse{}}
	restarted := contractServiceAt(t, after, c, dir)
	text, err := restarted.Fetch(t.Context(), "agy")
	if err != nil || !strings.Contains(text, "first") || len(after.calls) != 0 {
		t.Fatalf("restart %q %v calls %v", text, err, after.calls)
	}
}

func TestStaleCacheReturnsAtOnceAndRefreshesExactlyOnce(t *testing.T) {
	s, h, c := contractService(t)
	h.routes[agyURL] = contractResponse{status: 200, body: "## 1.0.0\n- old"}
	if _, err := s.Fetch(t.Context(), "agy"); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(cacheTTL)
	h.routes[agyURL] = contractResponse{status: 200, body: "## 1.0.0\n- new"}
	gate := make(chan struct{})
	s.http = gatedHTTP{h, gate}
	for range 3 {
		if text, err := fetchWithin(t, s, "agy"); err != nil || !strings.Contains(text, "old") {
			t.Fatalf("stale read %q %v", text, err)
		}
	}
	close(gate)
	settle(s)
	if len(h.calls) != 2 {
		t.Fatalf("refreshes %v", h.calls)
	}
	if text, err := s.Fetch(t.Context(), "agy"); err != nil || !strings.Contains(text, "new") {
		t.Fatalf("after refresh %q %v", text, err)
	}
}

func TestMissingTargetForcesOneSynchronousFetch(t *testing.T) {
	s, h, c := contractService(t)
	h.routes[agyURL] = contractResponse{status: 200, body: "## 1.0.0\n- first"}
	if _, err := s.Fetch(t.Context(), "agy"); err != nil {
		t.Fatal(err)
	}
	if got := s.Lookup(t.Context(), "local", "agy", "", "1.0.0"); !got.Found || len(h.calls) != 1 {
		t.Fatalf("cached target %+v calls %v", got, h.calls)
	}
	c.now = c.now.Add(cacheTTL)
	h.routes[agyURL] = contractResponse{status: 200, body: "## 1.1.0\n- second\n## 1.0.0\n- first"}
	got := s.Lookup(t.Context(), "local", "agy", "", "1.1.0")
	if !got.Found || got.Sections[0].Version != "1.1.0" || len(h.calls) != 2 {
		t.Fatalf("new release %+v calls %v", got, h.calls)
	}
}

func TestConcurrentCallersShareOneFetch(t *testing.T) {
	s, h, _ := contractService(t)
	h.routes[agyURL] = contractResponse{status: 200, body: "## 1.0.0\n- shared"}
	gate := make(chan struct{})
	s.http = gatedHTTP{h, gate}
	var wg sync.WaitGroup
	results := make([]string, 8)
	errs := make([]error, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = s.Fetch(context.Background(), "agy")
		}()
	}
	close(gate)
	wg.Wait()
	for i := range results {
		if errs[i] != nil || !strings.Contains(results[i], "shared") {
			t.Fatalf("caller %d: %q %v", i, results[i], errs[i])
		}
	}
	if !slices.Equal(h.calls, []string{agyURL}) {
		t.Fatalf("calls %v", h.calls)
	}
}

func TestPrimaryLackingTheVersionIsNotRefetchedWithinTheTTL(t *testing.T) {
	const releases = "https://api.github.com/repos/google-antigravity/antigravity-cli/releases?per_page=30"
	s, h, c := contractService(t)
	h.routes[agyURL] = contractResponse{status: 200, body: "## 1.0.0\n- first"}
	h.routes[releases] = contractResponse{status: 200, body: `[{"tag_name":"v1.5.0","body":"## Features\n- long release","draft":false,"prerelease":false}]`}
	for i := range 2 {
		got := s.Lookup(t.Context(), "local", "agy", "", "1.5.0")
		if !got.Found {
			t.Fatalf("lookup %d: %+v", i, got)
		}
		settle(s)
	}
	if !slices.Equal(h.calls, []string{agyURL, releases}) {
		t.Fatalf("calls %v", h.calls)
	}
	c.now = c.now.Add(cacheTTL)
	s.Lookup(t.Context(), "local", "agy", "", "1.5.0")
	settle(s)
	if len(h.calls) != 4 || h.calls[2] != agyURL {
		t.Fatalf("after ttl calls %v", h.calls)
	}
}
