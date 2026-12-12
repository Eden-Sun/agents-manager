package balance

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const fallbackKey = "test-admin-key"

const fallbackDailyOK = `{"data":[{"starting_at":"2026-11-02T00:00:00Z","ending_at":"2026-11-03T00:00:00Z","results":[{"amount":"100"}]}],"has_more":false}`

const fallbackHourlyOK = `{"data":[],"has_more":false}`

type fallbackKeys struct {
	err error
}

func (k fallbackKeys) ReadKey(context.Context, string) (string, error) {
	if k.err != nil {
		return "", k.err
	}
	return fallbackKey, nil
}

type fallbackAPI struct {
	hourly func() *http.Response
	daily  func() *http.Response
	calls  map[string]int
}

func (a *fallbackAPI) http() *portstest.FakeAPIHTTP {
	return &portstest.FakeAPIHTTP{Handle: func(req *http.Request) (*http.Response, error) {
		switch u := req.URL.String(); {
		case strings.Contains(u, "/analytics/cost"):
			a.calls["hourly"]++
			return a.hourly(), nil
		case strings.Contains(u, "/cost_report"):
			a.calls["daily"]++
			return a.daily(), nil
		}
		return nil, errors.New("unexpected url " + req.URL.String())
	}}
}

func fallbackReply(status int, body string) func() *http.Response {
	return func() *http.Response { return reportResponse(status, body) }
}

func fallbackSource(t *testing.T, keys fallbackKeys, official *Official, now time.Time) Source {
	t.Helper()
	_, db := testdb.Fresh(t, `INSERT INTO api_bot_attempts (id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,estimated_microusd,pricing_version,created_at,provider) VALUES
 ('f',1,0,'h','standard','recorded',200000,200000,'v1','2026-11-04T08:00:00Z','anthropic');`)
	return Source{DB: db, Files: portstest.NewFakeLocalFS(nil), DataDir: "/data", Keys: keys, Official: official, Now: func() time.Time { return now }}
}

func fallbackCfg() config.ClaudeAPICfg {
	anchorUSD, anchorAt, keyFile := 100.0, "2026-11-01T12:00:00Z", "/keys/admin"
	return config.ClaudeAPICfg{Enabled: true, BalanceAnchorUSD: &anchorUSD, BalanceAnchorAt: &anchorAt, AdminKeyFile: &keyFile}
}

func fallbackNow(t *testing.T) time.Time {
	t.Helper()
	return contractTime(t, "2026-11-04T15:00:00Z")
}

func fallbackBreakdown(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	b, ok := body["breakdown"].(map[string]any)
	if !ok {
		t.Fatalf("no breakdown in %v", body)
	}
	return b
}

func TestAnalyticsFailureFallsBackToTheDailyReport(t *testing.T) {
	api := &fallbackAPI{hourly: fallbackReply(500, "boom"), daily: fallbackReply(200, fallbackDailyOK), calls: map[string]int{}}
	o := &Official{HTTP: api.http(), Clock: portstest.NewFakeClock(0)}
	body, err := fallbackSource(t, fallbackKeys{}, o, fallbackNow(t)).Claude(context.Background(), fallbackCfg())
	if err != nil {
		t.Fatal(err)
	}
	if got := fallbackBreakdown(t, body)["report_usd"]; got != 1.0 || body["error"] == nil {
		t.Fatalf("report_usd=%v error=%v", got, body["error"])
	}
	if api.calls["hourly"] != 1 || api.calls["daily"] != 1 {
		t.Fatalf("requests=%v", api.calls)
	}
}

func TestBothReportsFailingStillAnswersFromTheLocalLedger(t *testing.T) {
	api := &fallbackAPI{hourly: fallbackReply(500, "boom"), daily: fallbackReply(500, "boom"), calls: map[string]int{}}
	o := &Official{HTTP: api.http(), Clock: portstest.NewFakeClock(0)}
	body, err := fallbackSource(t, fallbackKeys{}, o, fallbackNow(t)).Claude(context.Background(), fallbackCfg())
	if err != nil {
		t.Fatalf("error=%v", err)
	}
	b := fallbackBreakdown(t, body)
	if b["report_usd"] != 0.0 || b["recent_local_usd"] != 0.2 || body["error"] == nil {
		t.Fatalf("%v", body)
	}
}

func TestAnErrorBodyNeverEchoesTheAdminKey(t *testing.T) {
	bad := fallbackReply(401, "bad key "+fallbackKey)
	api := &fallbackAPI{hourly: bad, daily: bad, calls: map[string]int{}}
	o := &Official{HTTP: api.http(), Clock: portstest.NewFakeClock(0)}
	body, err := fallbackSource(t, fallbackKeys{}, o, fallbackNow(t)).Claude(context.Background(), fallbackCfg())
	if err != nil {
		t.Fatal(err)
	}
	msg, _ := body["error"].(string)
	if strings.Contains(msg, fallbackKey) || !strings.Contains(msg, "<redacted>") {
		t.Fatalf("error=%q", msg)
	}
}

func TestAnUnreadableAdminKeyMakesNoRequestAndKeepsTheLocalLedger(t *testing.T) {
	api := &fallbackAPI{hourly: fallbackReply(200, fallbackHourlyOK), daily: fallbackReply(200, fallbackDailyOK), calls: map[string]int{}}
	o := &Official{HTTP: api.http(), Clock: portstest.NewFakeClock(0)}
	body, err := fallbackSource(t, fallbackKeys{err: errors.New("permission denied")}, o, fallbackNow(t)).Claude(context.Background(), fallbackCfg())
	if err != nil {
		t.Fatal(err)
	}
	if len(api.calls) != 0 {
		t.Fatalf("requests=%v", api.calls)
	}
	if fallbackBreakdown(t, body)["recent_local_usd"] != 0.2 || body["error"] != "admin key unavailable" {
		t.Fatalf("%v", body)
	}
}

func TestAReadableKeyWithoutOfficialIsNotWired(t *testing.T) {
	_, err := fallbackSource(t, fallbackKeys{}, nil, fallbackNow(t)).Claude(context.Background(), fallbackCfg())
	if !errors.Is(err, ErrNoOfficial) {
		t.Fatalf("error=%v", err)
	}
}

func TestAHealthyHourlyReportIsCachedForThreeMinutes(t *testing.T) {
	api := &fallbackAPI{hourly: fallbackReply(200, fallbackHourlyOK), daily: fallbackReply(200, fallbackDailyOK), calls: map[string]int{}}
	clock := portstest.NewFakeClock(0)
	o := &Official{HTTP: api.http(), Clock: clock}
	src := fallbackSource(t, fallbackKeys{}, o, fallbackNow(t))
	for i, advance := range []time.Duration{0, 179 * time.Second, time.Second} {
		clock.Advance(advance)
		if _, err := src.Claude(context.Background(), fallbackCfg()); err != nil {
			t.Fatal(err)
		}
		want := 1
		if i == 2 {
			want = 2
		}
		if api.calls["hourly"] != want {
			t.Fatalf("step=%d hourly requests=%d want=%d", i, api.calls["hourly"], want)
		}
	}
}
