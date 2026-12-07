package releasetriagecheck

import (
	"io"
	"strings"
	"time"
)

const fakeBase = "https://fake.invalid"

type route struct {
	status   int
	body     string
	endless  bool
	statuses []int
}

type fakeHTTP struct {
	routes   map[string]route
	seen     []string
	pinned   []bool
	calls    map[string]int
	produced int
}

func newFakeHTTP(routes map[string]route) *fakeHTTP {
	return &fakeHTTP{routes: routes, calls: map[string]int{}}
}

func ok(body string) route {
	return route{status: 200, body: body}
}

func (f *fakeHTTP) Get(url string, pinned bool) (Response, error) {
	f.seen = append(f.seen, url)
	f.pinned = append(f.pinned, pinned)
	n := f.calls[url]
	f.calls[url] = n + 1
	r, found := f.routes[url]
	if !found {
		r = route{status: 404, body: "not found"}
	}
	if len(r.statuses) > 0 {
		idx := n
		if idx >= len(r.statuses) {
			idx = len(r.statuses) - 1
		}
		r.status = r.statuses[idx]
	}
	if r.endless {
		return Response{Status: 200, Length: -1, Body: endlessBody{produced: &f.produced}}, nil
	}
	return Response{Status: r.status, Length: int64(len(r.body)), Body: io.NopCloser(strings.NewReader(r.body))}, nil
}

type endlessBody struct {
	produced *int
}

func (e endlessBody) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	*e.produced += len(p)
	return len(p), nil
}

func (e endlessBody) Close() error { return nil }

func (f *fakeHTTP) paths() []string {
	out := []string{}
	for _, u := range f.seen {
		out = append(out, strings.TrimPrefix(u, fakeBase))
	}
	return out
}

func testSource() FeedSource {
	return FeedSource{
		AgyChangelog: fakeBase + "/agy/CHANGELOG.md",
		AgyReleases:  fakeBase + "/agy/releases",
		GrokStable:   fakeBase + "/grok/stable",
		GrokBase:     fakeBase + "/grok/changelogs",
		Allowed:      []string{fakeBase + "/"},
	}
}

var fastDelays = []time.Duration{time.Millisecond, time.Millisecond}

type fakeRunner struct {
	out   string
	err   error
	calls int
}

func (f *fakeRunner) Sh(script string, timeout time.Duration) (string, error) {
	f.calls++
	return f.out, f.err
}
