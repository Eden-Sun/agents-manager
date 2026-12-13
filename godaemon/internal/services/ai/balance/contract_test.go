package balance

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func contractTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, e := time.Parse(time.RFC3339, s)
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func contractBucket(start, end, cents string) Bucket {
	return Bucket{StartingAt: start, EndingAt: end, Results: []Amount{{Amount: &cents}}}
}

func TestClaudeDailyMatchesRustAcrossDays(t *testing.T) {
	anchor := contractTime(t, "2026-11-01T12:00:00Z")
	now := contractTime(t, "2026-11-04T15:00:00Z")
	buckets := []Bucket{contractBucket("2026-11-02T00:00:00Z", "2026-11-03T00:00:00Z", "23.5018"), contractBucket("2026-11-03T00:00:00Z", "2026-11-04T00:00:00Z", "100.0000")}
	attempts := []Attempt{{At: "2026-11-01T10:00:00Z", MicroUSD: 500000}, {At: "2026-11-01T14:00:00Z", MicroUSD: 100000}, {At: "2026-11-02T10:00:00Z", MicroUSD: 300000}, {At: "2026-11-04T08:00:00Z", MicroUSD: 200000}, {At: "2026-11-04T09:00:00Z", MicroUSD: 6530000, Uncertain: true}}
	c, err := daily(100, anchor, buckets, attempts, now)
	if err != nil {
		t.Fatal(err)
	}
	if c.TDayLocalUSD != 0.1 || c.ReportUSD != 1.235018 || c.RecentLocalUSD != 0.2 || c.SpentUSD != 0.1+1.235018+0.2 || c.UncertainUSD != 6.53 || c.LocalSince != "2026-11-04T00:00:00.000Z" {
		t.Fatalf("%+v", c)
	}
}

func TestClaudeHourlyMatchesRustAndMissingRefresh(t *testing.T) {
	anchor := contractTime(t, "2026-11-15T05:52:10Z")
	now := contractTime(t, "2026-11-15T11:20:00Z")
	refresh := contractTime(t, "2026-11-15T10:39:59Z")
	buckets := []Bucket{contractBucket("2026-11-15T07:00:00Z", "2026-11-15T08:00:00Z", "125.02"), contractBucket("2026-11-15T08:00:00Z", "2026-11-15T09:00:00Z", "629.80")}
	attempts := []Attempt{{At: "2026-11-15T05:55:00Z", MicroUSD: 400000}, {At: "2026-11-15T08:30:00Z", MicroUSD: 9000000, Uncertain: true}, {At: "2026-11-15T10:50:00Z", MicroUSD: 6880000}, {At: "2026-11-15T11:00:00Z", MicroUSD: 6530000, Uncertain: true}}
	c, err := hourly(98.14, anchor, buckets, &refresh, attempts, now)
	if err != nil {
		t.Fatal(err)
	}
	if c.TDayLocalUSD != 0.4 || c.ReportUSD != 1.2502+6.298 || c.RecentLocalUSD != 6.88 || c.UncertainUSD != 6.53 || c.ReportThrough == nil || *c.ReportThrough != "2026-11-15T10:00:00.000Z" {
		t.Fatalf("%+v", c)
	}
	c, err = hourly(10, anchor, buckets, nil, []Attempt{{At: "2026-11-15T06:30:00Z", MicroUSD: 1000000}}, now)
	if err != nil || c.ReportThrough != nil || c.RemainingUSD != 9 {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestClaudeInvalidCostIsAnError(t *testing.T) {
	anchor := contractTime(t, "2026-11-01T12:00:00Z")
	now := contractTime(t, "2026-11-04T15:00:00Z")
	_, err := daily(10, anchor, []Bucket{contractBucket("2026-11-02T00:00:00Z", "2026-11-03T00:00:00Z", "broken")}, nil, now)
	if err == nil || !strings.Contains(err.Error(), "invalid cost_report amount") {
		t.Fatalf("error=%v", err)
	}
}

func TestOpenAIOnlyCountsItsAttemptsAfterAnchorAndSeparatesUncertain(t *testing.T) {
	_, db := testdb.Fresh(t, `INSERT INTO api_bot_attempts (id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,estimated_microusd,pricing_version,created_at,provider) VALUES
 ('a',1,0,'h','standard','recorded',9000000,9000000,'v1','2026-11-02T00:00:00Z','openai'),
 ('b',1,0,'h','standard','recorded',1500000,1500000,'v1','2026-11-12T01:00:00Z','openai'),
 ('c',1,0,'h','standard','unknown',2000000,NULL,'v1','2026-11-12T02:00:00Z','openai'),
 ('d',1,0,'h','standard','recorded',5000000,5000000,'v1','2026-11-12T03:00:00Z','anthropic');`)
	files := portstest.NewFakeLocalFS(nil)
	files.Seed("/data/claude-api/spend.jsonl", []byte("{\"at\":\"2026-11-12T04:00:00Z\",\"use_case\":\"voice_input\",\"model\":\"gpt-transcribe\",\"provider\":\"openai\",\"microusd\":938}\n{\"at\":\"2026-11-12T05:00:00Z\",\"use_case\":\"voice_input\",\"model\":\"gpt-transcribe\",\"provider\":\"openai\",\"uncertain\":true}\n{\"at\":\"2026-11-12T06:00:00Z\",\"provider\":\"gemini\",\"microusd\":9000000}\n"), 0o600)
	anchor := 20.0
	at := "2026-11-10T00:00:00Z"
	s := Source{DB: db, Files: files, DataDir: "/data", Now: func() time.Time { return contractTime(t, "2026-11-13T00:00:00Z") }}
	body, err := s.OpenAI(context.Background(), config.OpenAICfg{Enabled: true, BalanceAnchorUSD: &anchor, BalanceAnchorAt: &at})
	if err != nil || body["spent_usd"] != 1.5+0.000938 || body["remaining_usd"] != 20-(1.5+0.000938) || body["uncertain_usd"] != 2.0 || body["remaining_floor_usd"] != 20-(1.5+0.000938)-2.0 || body["uncertain_calls"] != 1 {
		t.Fatalf("%v %v", body, err)
	}
}

func TestGeminiBalanceCountsOnlyAfterAnchorAndCountsUncertainCalls(t *testing.T) {
	_, db := testdb.Fresh(t, `INSERT INTO api_bot_attempts (id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,estimated_microusd,pricing_version,created_at,provider) VALUES
 ('d',1,0,'h','standard','recorded',5000000,5000000,'v1','2026-11-12T03:00:00Z','anthropic');`)
	files := portstest.NewFakeLocalFS(nil)
	files.Seed("/data/claude-api/spend.jsonl", []byte("{\"at\":\"2026-11-12T04:00:00Z\",\"use_case\":\"message_translate\",\"model\":\"gemini-4-hydrogen\",\"provider\":\"gemini\",\"microusd\":500000}\n{\"at\":\"2026-11-12T05:00:00Z\",\"use_case\":\"voice_input\",\"model\":\"gemini-9-ultra\",\"provider\":\"gemini\",\"uncertain\":true}\n{\"at\":\"2026-11-12T06:00:00Z\",\"provider\":\"openai\",\"microusd\":9000000}\n{\"at\":\"2026-11-01T00:00:00Z\",\"provider\":\"gemini\",\"microusd\":9000000}\n"), 0o600)
	anchor := 20.0
	at := "2026-11-10T00:00:00Z"
	s := Source{DB: db, Files: files, DataDir: "/data", Now: func() time.Time { return contractTime(t, "2026-11-13T00:00:00Z") }}
	body, err := s.Gemini(context.Background(), config.GeminiCfg{Enabled: true, BalanceAnchorUSD: &anchor, BalanceAnchorAt: &at})
	if err != nil || body["configured"] != true || body["spent_usd"] != 0.5 || body["remaining_usd"] != 19.5 || body["uncertain_calls"] != 1 {
		t.Fatalf("%v %v", body, err)
	}
	off, err := s.Gemini(context.Background(), config.GeminiCfg{Enabled: false, BalanceAnchorUSD: &anchor, BalanceAnchorAt: &at})
	if err != nil || off["configured"] != false {
		t.Fatalf("disabled gemini must not be configured: %v %v", off, err)
	}
	noAnchor, err := s.Gemini(context.Background(), config.GeminiCfg{Enabled: true})
	if err != nil || noAnchor["configured"] != false {
		t.Fatalf("missing anchor must not be configured: %v %v", noAnchor, err)
	}
}
