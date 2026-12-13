package balance

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func reportResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func TestCostReportCombinesEveryPage(t *testing.T) {
	httpFake := &portstest.FakeAPIHTTP{Handle: func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("page") == "next token" {
			return reportResponse(200, `{"data":[{"starting_at":"2026-01-01T00:00:00Z","ending_at":"2026-01-02T00:00:00Z","results":[{"amount":"250"}]}],"has_more":false}`), nil
		}
		return reportResponse(200, `{"data":[{"starting_at":"2026-01-01T00:00:00Z","ending_at":"2026-01-02T00:00:00Z","results":[{"amount":"125"}]}],"has_more":true,"next_page":"next token"}`), nil
	}}
	o := Official{HTTP: httpFake, Clock: portstest.NewFakeClock(0)}
	buckets, err := o.costReport(context.Background(), "key", "start")
	if err != nil {
		t.Fatal(err)
	}
	var total float64
	for _, b := range buckets {
		v, err := b.usd()
		if err != nil {
			t.Fatal(err)
		}
		total += v
	}
	if total != 3.75 || len(httpFake.Seen()) != 2 {
		t.Fatalf("total=%v requests=%d", total, len(httpFake.Seen()))
	}
}

func TestCostReportRejectsPartialResultsWhenNextPageFails(t *testing.T) {
	httpFake := &portstest.FakeAPIHTTP{Handle: func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("page") != "" {
			return reportResponse(500, "failure"), nil
		}
		return reportResponse(200, `{"data":[{"starting_at":"2026-01-01T00:00:00Z","ending_at":"2026-01-02T00:00:00Z","results":[{"amount":"125"}]}],"has_more":true,"next_page":"next"}`), nil
	}}
	o := Official{HTTP: httpFake, Clock: portstest.NewFakeClock(0)}
	buckets, err := o.costReport(context.Background(), "key", "start")
	if err == nil || len(buckets) != 0 || len(httpFake.Seen()) != 2 {
		t.Fatalf("buckets=%v error=%v requests=%d", buckets, err, len(httpFake.Seen()))
	}
}

func TestCostReportUsesCachedResultsUntilExpiry(t *testing.T) {
	httpFake := &portstest.FakeAPIHTTP{Handle: func(*http.Request) (*http.Response, error) {
		return reportResponse(200, `{"data":[],"has_more":false}`), nil
	}}
	clock := portstest.NewFakeClock(0)
	o := Official{HTTP: httpFake, Clock: clock}
	for i, advance := range []time.Duration{0, 599 * time.Second, time.Second} {
		clock.Advance(advance)
		if _, err := o.costReport(context.Background(), "key", "start"); err != nil {
			t.Fatal(err)
		}
		want := 1
		if i == 2 {
			want = 2
		}
		if got := len(httpFake.Seen()); got != want {
			t.Fatalf("step=%d requests=%d want=%d", i, got, want)
		}
	}
}

func TestAPageCursorThatRepeatsStopsThePagingWithAnError(t *testing.T) {
	const more = `"has_more":true,"next_page":"same token"`
	for name, call := range map[string]func(o *Official) error{
		"cost_report": func(o *Official) error {
			_, err := o.costReport(context.Background(), "key", "start")
			return err
		},
		"analytics/cost": func(o *Official) error {
			_, _, err := o.analyticsCost(context.Background(), "key", "start", "end")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			httpFake := &portstest.FakeAPIHTTP{Handle: func(*http.Request) (*http.Response, error) {
				calls++
				if calls > 50 {
					return reportResponse(200, `{"data":[],"has_more":false}`), nil
				}
				return reportResponse(200, `{"data":[],`+more+`}`), nil
			}}
			o := Official{HTTP: httpFake, Clock: portstest.NewFakeClock(0)}
			if err := call(&o); err == nil || calls != 2 {
				t.Fatalf("error=%v requests=%d", err, calls)
			}
		})
	}
}
