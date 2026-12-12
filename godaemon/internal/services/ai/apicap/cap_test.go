package apicap

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func req(t *testing.T, raw string) PutRequest {
	t.Helper()
	var r PutRequest
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func defaults() Limits {
	return Limits{TurnTimeoutSecs: 1800, CommandTimeoutSecs: 600, MaxAPICallsPerTurn: 40}
}

func TestCapFieldDistinguishesAbsentNullAndNumber(t *testing.T) {
	if r := req(t, `{}`); r.CapUSD.Present {
		t.Fatal("absent")
	}
	if r := req(t, `{"cap_usd":null}`); !r.CapUSD.Present || r.CapUSD.Value != nil {
		t.Fatal("null")
	}
	if r := req(t, `{"cap_usd":5.0}`); !r.CapUSD.Present || r.CapUSD.Value == nil || *r.CapUSD.Value != 5 {
		t.Fatal("number")
	}
	var r PutRequest
	if json.Unmarshal([]byte(`{"cap_usd":"x"}`), &r) == nil {
		t.Fatal("string cap")
	}
}

func TestPutChangesTurnLimitsWithoutTouchingTheCap(t *testing.T) {
	l := defaults()
	Apply(&l, req(t, `{"cap_usd":7.5}`), "2026-12-11T00:00:00Z")
	if l.TotalCapUSD == nil || *l.TotalCapUSD != 7.5 || l.TotalCapSince == nil || *l.TotalCapSince != "2026-12-11T00:00:00Z" {
		t.Fatal(l)
	}
	body := req(t, `{"turn_timeout_secs":2400,"max_api_calls_per_turn":30}`)
	if reason := Validate(body, l); reason != "" {
		t.Fatal(reason)
	}
	Apply(&l, body, "later")
	out := Body(l, 1.25)
	if out["turn_timeout_secs"] != uint64(2400) || out["max_api_calls_per_turn"] != uint32(30) || *out["cap_usd"].(*float64) != 7.5 || *out["since"].(*string) != "2026-12-11T00:00:00Z" || out["spent_usd"] != 1.25 {
		t.Fatal(out)
	}
	Apply(&l, req(t, `{"cap_usd":null}`), "later")
	out = Body(l, 0)
	if out["cap_usd"].(*float64) != nil || out["since"].(*string) != nil || out["turn_timeout_secs"] != uint64(2400) {
		t.Fatal(out)
	}
	raw, _ := json.Marshal(out)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if v, ok := m["cap_usd"]; !ok || v != nil {
		t.Fatal(string(raw))
	}
	if _, ok := m["clear_tool_uses_at_input_tokens"]; !ok {
		t.Fatal(string(raw))
	}
}

func TestPutRejectsOutOfRangeAndBelowCommandTimeout(t *testing.T) {
	l := defaults()
	for raw, want := range map[string]string{
		`{"turn_timeout_secs":0}`:                                      "invalid_turn_timeout_secs",
		`{"turn_timeout_secs":3601}`:                                   "invalid_turn_timeout_secs",
		`{"max_api_calls_per_turn":0}`:                                 "invalid_max_api_calls_per_turn",
		`{"max_api_calls_per_turn":65}`:                                "invalid_max_api_calls_per_turn",
		`{"turn_timeout_secs":599}`:                                    "turn_timeout_below_command_timeout",
		`{"cap_usd":-0.01}`:                                            "invalid_cap_usd",
		`{"auto_lower_effort_turn_cost_microusd":9223372036854775808}`: "invalid_auto_lower_effort_turn_cost_microusd",
	} {
		if got := Validate(req(t, raw), l); got != want {
			t.Fatalf("%s: %q", raw, got)
		}
	}
	for _, raw := range []string{`{"turn_timeout_secs":1,"max_api_calls_per_turn":1}`, `{"turn_timeout_secs":3600,"max_api_calls_per_turn":64}`, `{"turn_timeout_secs":600}`, `{"cap_usd":0}`, `{"cap_usd":null}`, `{"auto_lower_effort_turn_cost_microusd":9223372036854775807}`, `{}`} {
		lim := l
		if raw == `{"turn_timeout_secs":1,"max_api_calls_per_turn":1}` {
			lim.CommandTimeoutSecs = 1
		}
		if got := Validate(req(t, raw), lim); got != "" {
			t.Fatalf("%s: %q", raw, got)
		}
	}
	inf, nan := math.Inf(1), math.NaN()
	for _, v := range []*float64{&inf, &nan} {
		if Validate(PutRequest{CapUSD: Optional[float64]{Present: true, Value: v}}, l) != "invalid_cap_usd" {
			t.Fatal(*v)
		}
	}
}

func TestPutAndGetAutoLowerEffortTurnCost(t *testing.T) {
	l := defaults()
	Apply(&l, req(t, `{"auto_lower_effort_turn_cost_microusd":500000}`), "now")
	if l.AutoLowerEffortTurnCostMicrousd == nil || *l.AutoLowerEffortTurnCostMicrousd != 500000 {
		t.Fatal(l)
	}
	Apply(&l, req(t, `{}`), "now")
	if l.AutoLowerEffortTurnCostMicrousd == nil {
		t.Fatal("absent keeps the value")
	}
	Apply(&l, req(t, `{"auto_lower_effort_turn_cost_microusd":0}`), "now")
	if l.AutoLowerEffortTurnCostMicrousd != nil {
		t.Fatal("zero clears")
	}
	Apply(&l, req(t, `{"auto_lower_effort_turn_cost_microusd":5}`), "now")
	Apply(&l, req(t, `{"auto_lower_effort_turn_cost_microusd":null}`), "now")
	if l.AutoLowerEffortTurnCostMicrousd != nil || l.TotalCapUSD != nil {
		t.Fatal("null clears and the cap stays unset", l)
	}
}

func TestCheckAddsTheReservationToTheSpend(t *testing.T) {
	cap, since, empty := 1.0, "2026-01-01T00:00:00Z", ""
	if r := Check(900_000, 200_000, &cap, &since); r == nil || r.CapUSD != 1 || r.SpentUSD != 0.9 {
		t.Fatal(r)
	}
	if Check(900_000, 100_000, &cap, &since) != nil {
		t.Fatal("exactly the cap is allowed")
	}
	if Check(1_000_001, -5, &cap, &since) == nil || Check(1_000_000, -5, &cap, &since) != nil {
		t.Fatal("a negative reservation counts as zero")
	}
	neg := -1.0
	for _, c := range []struct {
		cap   *float64
		since *string
	}{{nil, &since}, {&neg, &since}, {&cap, nil}, {&cap, &empty}} {
		if Check(math.MaxInt64, 1, c.cap, c.since) != nil {
			t.Fatal("no cap configured", c)
		}
	}
	if Check(math.MaxInt64, math.MaxInt64, &cap, &since) == nil {
		t.Fatal("saturating add must still refuse")
	}
	if r := CheckMicro(10, 1, 10); r == nil || r.CapUSD != 0.00001 || r.SpentUSD != 0.00001 {
		t.Fatal(r)
	}
	if CheckMicro(11, -3, 10) == nil {
		t.Fatal("a negative reservation must not offset the spend")
	}
	if CheckMicro(10, 0, 10) != nil || CheckMicro(10, -3, 10) != nil || CheckMicro(math.MaxInt64, 1, math.MaxInt64) != nil || CheckMicro(math.MaxInt64-1, 5, math.MaxInt64-1) == nil {
		t.Fatal("CheckMicro")
	}
	rounded := 0.0000015
	if Check(1, 1, &rounded, &since) != nil || Check(2, 1, &rounded, &since) == nil {
		t.Fatal("cap rounds to the nearest microdollar")
	}
}

func TestSpentCountsOnlyTheProviderSinceTheCapWasSet(t *testing.T) {
	dir, ro := testdb.Fresh(t, "")
	_ = ro.Close()
	rw, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	ins := func(id, state string, reserved int64, estimated any, at, provider string) {
		t.Helper()
		if _, err := rw.Exec(`INSERT INTO api_bot_attempts (id, generation, ordinal, request_hash, requested_speed, state, reserved_microusd, estimated_microusd, pricing_version, created_at, provider) VALUES (?, 1, 0, 'h', 'standard', ?, ?, ?, 'p', ?, ?)`, id, state, reserved, estimated, at, provider); err != nil {
			t.Fatal(err)
		}
	}
	ins("a", "recorded", 100, int64(7), "2026-02-01T00:00:00Z", "anthropic")
	ins("b", "recorded", 100, nil, "2026-02-01T00:00:00Z", "anthropic")
	ins("c", "reserved", 30, nil, "2026-02-01T00:00:00Z", "anthropic")
	ins("d", "unknown", 50, nil, "2026-02-01T00:00:00Z", "anthropic")
	ins("e", "unknown", 50, int64(4), "2026-02-01T00:00:00Z", "anthropic")
	ins("f", "failed", 1000, int64(1000), "2026-02-01T00:00:00Z", "anthropic")
	ins("g", "recorded", 1000, int64(1000), "2025-12-31T00:00:00Z", "anthropic")
	ins("h", "recorded", 1000, int64(1000), "2026-02-01T00:00:00Z", "openai")
	spent, err := db.ProviderSpentMicrousd(context.Background(), rw, db.ProviderAnthropic, "2026-01-01T00:00:00Z")
	if err != nil || spent != 7+30+50+4 {
		t.Fatal(spent, err)
	}
}
