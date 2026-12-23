package changelog

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

type contractClock struct {
	ports.Clock
	now   time.Time
	waits []time.Duration
}

func (c *contractClock) Now() time.Time { return c.now }
func (c *contractClock) Sleep(_ context.Context, d time.Duration) error {
	c.waits = append(c.waits, d)
	return nil
}

type contractResponse struct {
	status         int
	body, location string
	length         int64
}
type contractHTTP struct {
	ports.APIHTTPPort
	calls  []string
	routes map[string]contractResponse
}

func (h *contractHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	u := r.URL.String()
	h.calls = append(h.calls, u)
	v, ok := h.routes[u]
	if !ok {
		v = contractResponse{status: 404}
	}
	hdr := http.Header{}
	if v.location != "" {
		hdr.Set("Location", v.location)
	}
	return &http.Response{StatusCode: v.status, Header: hdr, Body: io.NopCloser(strings.NewReader(v.body)), ContentLength: v.length, Request: r}, nil
}
func contractService(t *testing.T) (*Service, *contractHTTP, *contractClock) {
	t.Helper()
	h := &contractHTTP{routes: map[string]contractResponse{}}
	c := &contractClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	return contractServiceAt(t, h, c, t.TempDir()), h, c
}

func contractServiceAt(t *testing.T, h ports.APIHTTPPort, c ports.Clock, dir string) *Service {
	t.Helper()
	s, err := New(t.Context(), h, c, func(context.Context, string, string) (string, error) { return "1.0.0", nil }, localfs.New(), &testBg{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type testBg struct{ wg sync.WaitGroup }

func (b *testBg) PortMode() ports.Mode { return ports.ModeReplay }

func (b *testBg) Go(ctx context.Context, _ string, fn func(context.Context)) {
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		fn(ctx)
	}()
}

func (b *testBg) Wait() { b.wg.Wait() }

func settle(s *Service) { s.bg.(*testBg).Wait() }

func TestChangelogCacheExpiryAndFailureThreshold(t *testing.T) {
	s, h, c := contractService(t)
	h.routes[agyURL] = contractResponse{status: 200, body: "## 1.0.0\n- first"}
	for i := 0; i < 2; i++ {
		if _, err := s.Fetch(context.Background(), "agy"); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.calls) != 1 {
		t.Fatalf("fresh cache requests %v", h.calls)
	}
	c.now = c.now.Add(600 * time.Second)
	h.routes[agyURL] = contractResponse{status: 404}
	h.routes[agyReleasesAPI] = contractResponse{status: 404}
	for i := 0; i < 5; i++ {
		text, err := s.Fetch(context.Background(), "agy")
		if i < 4 && (err != nil || !strings.Contains(text, "first")) {
			t.Fatalf("failure %d: %q %v", i, text, err)
		}
		if i == 4 && err == nil {
			t.Fatal("fifth failure accepted")
		}
		settle(s)
	}
	if len(h.calls) != 11 {
		t.Fatalf("requests %v", h.calls)
	}
}

func TestChangelogRetriesFiveHundredsTwice(t *testing.T) {
	s, h, c := contractService(t)
	h.routes[upstreamupdate.GrokStableURL] = contractResponse{status: 503}
	_, err := s.fetchFeed(context.Background(), "grok")
	if err == nil || len(h.calls) != 3 || len(c.waits) != 2 || c.waits[0] != 500*time.Millisecond || c.waits[1] != time.Second {
		t.Fatalf("err=%v calls=%v waits=%v", err, h.calls, c.waits)
	}
}

func TestPinnedFeedRejectsOffListRedirectsAndOversize(t *testing.T) {
	s, h, _ := contractService(t)
	ctx := context.Background()
	if _, err := s.getPinned(ctx, allowedPrefixes, "https://evil.example/file", 20, "test"); err == nil || len(h.calls) != 0 {
		t.Fatalf("off list err=%v calls=%v", err, h.calls)
	}
	h.routes[agyURL] = contractResponse{status: 302, location: "https://evil.example/file"}
	if _, err := s.getPinned(ctx, allowedPrefixes, agyURL, 20, "test"); err == nil || len(h.calls) != 1 {
		t.Fatalf("redirect err=%v calls=%v", err, h.calls)
	}
	h.routes[agyURL] = contractResponse{status: 200, body: strings.Repeat("x", 21), length: -1}
	if _, err := s.getPinned(ctx, allowedPrefixes, agyURL, 20, "test"); err == nil {
		t.Fatal("oversize accepted")
	}
}

func TestGrokHostilePointersNeverBecomeURLs(t *testing.T) {
	for _, body := range []string{"../../evil", "1.0.67/../../evil", "http://evil.example/1.0.67", "1.0.67?x=1", "1.0.67\nhttp://evil.example/"} {
		s, h, _ := contractService(t)
		h.routes[upstreamupdate.GrokStableURL] = contractResponse{status: 200, body: body}
		if _, err := s.fetchFeed(context.Background(), "grok"); err == nil || len(h.calls) != 1 {
			t.Errorf("%q err=%v calls=%v", body, err, h.calls)
		}
	}
}

func TestAgyFallbackAndGrokVersionedFeed(t *testing.T) {
	s, h, _ := contractService(t)
	ctx := context.Background()
	h.routes[agyURL] = contractResponse{status: 302, location: "https://evil.example/file"}
	h.routes[agyReleasesAPI] = contractResponse{status: 200, body: `[{"tag_name":"1.4.6","draft":false,"prerelease":false,"body":"- Added a thing."}]`}
	text, err := s.fetchFeed(ctx, "agy")
	if err != nil || !strings.Contains(text, "1.4.6") || len(h.calls) != 2 || h.calls[0] != agyURL || h.calls[1] != agyReleasesAPI {
		t.Fatalf("agy %q %v calls=%v", text, err, h.calls)
	}
	h.calls = nil
	h.routes[upstreamupdate.GrokStableURL] = contractResponse{status: 200, body: "1.0.67\n"}
	url := grokBase + "/1.0.67.external.md"
	h.routes[url] = contractResponse{status: 200, body: "# 1.0.67\n- update"}
	text, err = s.fetchFeed(ctx, "grok")
	if err != nil || !strings.Contains(text, "1.0.67") || len(h.calls) != 2 || h.calls[0] != upstreamupdate.GrokStableURL || h.calls[1] != url {
		t.Fatalf("grok %q %v calls=%v", text, err, h.calls)
	}
}

func TestAnUnpinnedFeedLargerThanTheSourceCapIsRefused(t *testing.T) {
	s, h, _ := contractService(t)
	h.routes[claudeURL] = contractResponse{status: 200, body: strings.Repeat("x", maxSourceBytes), length: -1}
	if text, err := s.getFeed(context.Background(), claudeURL); err != nil || len(text) != maxSourceBytes {
		t.Fatalf("a feed at the cap: len=%d err=%v", len(text), err)
	}
	h.routes[claudeURL] = contractResponse{status: 200, body: strings.Repeat("x", maxSourceBytes+1), length: -1}
	if _, err := s.getFeed(context.Background(), claudeURL); err == nil || !strings.Contains(err.Error(), "超過") {
		t.Fatalf("a feed over the cap: %v", err)
	}
}
