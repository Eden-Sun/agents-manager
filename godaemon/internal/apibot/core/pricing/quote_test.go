package pricing

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func quoteOpts(model string, fast bool, maxTokens uint32, ttl1h bool) core.Options {
	return core.Options{Model: model, Effort: "high", Fast: fast, MaxTokens: maxTokens, ClearToolUsesKeep: 3, ClearToolUsesClearAtLeast: 5000, CacheTTL1h: ttl1h}
}

func envelopeOf(t *testing.T, opts core.Options, system any, messages []core.Message) *core.RequestEnvelope {
	t.Helper()
	env, err := core.NewRequestEnvelope(opts, system, messages)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func fixtureEnvelope(t *testing.T, fast bool, system any) *core.RequestEnvelope {
	return envelopeOf(t, quoteOpts(config.APIBotModel, fast, 1024, false), system, []core.Message{{Role: "user", Content: "fixture"}})
}

func usageResponse(t *testing.T, raw string) core.Response {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	return core.Response{ID: "fake", Model: config.APIBotModel, Content: []any{}, StopReason: "end_turn", Usage: v}
}

func boundOf(t *testing.T, env *core.RequestEnvelope) int64 {
	t.Helper()
	req, err := requestOf(env)
	if err != nil {
		t.Fatal(err)
	}
	n, err := req.InputTokenBound()
	if err != nil {
		t.Fatal(err)
	}
	return int64(n)
}

func reserveOf(t *testing.T, env *core.RequestEnvelope) int64 {
	t.Helper()
	q, err := DirectGlobal{}.Reserve(env)
	if err != nil {
		t.Fatal(err)
	}
	return q.ReservedMicrousd
}

func settleOf(env *core.RequestEnvelope, resp core.Response) (int64, error) {
	q, err := DirectGlobal{}.Settle(env, resp)
	return q.EstimatedMicrousd, err
}

func TestApprovedQuotesAreIntegerUpperBoundsAndRejectUntrustedUsage(t *testing.T) {
	standard, fast := fixtureEnvelope(t, false, "fixture"), fixtureEnvelope(t, true, "fixture")
	bound := boundOf(t, standard)
	if bound >= 10_000 {
		t.Fatal("a tiny request has a tiny input bound")
	}
	expected := (bound*50 + 1024*200 + 9) / 10
	if got := reserveOf(t, standard); got != expected || expected >= 100_000 {
		t.Fatalf("reserve %d want %d", got, expected)
	}
	fastBound := boundOf(t, fast)
	if got := reserveOf(t, fast); got != ((fastBound*50+1024*200)*2+9)/10 {
		t.Fatalf("fast reserve %d", got)
	}
	usage := usageResponse(t, `{"input_tokens":8,"output_tokens":12,"speed":"standard","cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_1h_input_tokens":0,"ephemeral_5m_input_tokens":0},"server_tool_use":{"web_fetch_requests":0,"web_search_requests":0},"service_tier":"standard","inference_geo":"global"}`)
	if got, err := settleOf(standard, usage); err != nil || got != 272 {
		t.Fatalf("settle %d %v", got, err)
	}
	if _, err := settleOf(fast, usage); err != nil {
		t.Fatalf("a standard reply to a fast request: %v", err)
	}
	for _, raw := range []string{
		`{"input_tokens":8,"output_tokens":12}`,
		`{"input_tokens":8,"output_tokens":12,"speed":"fast"}`,
		`{"input_tokens":1000001,"output_tokens":1,"speed":"standard"}`,
	} {
		if _, err := settleOf(standard, usageResponse(t, raw)); err == nil {
			t.Fatalf("%s must be refused", raw)
		}
	}
	for _, field := range []string{"cache_control", "service_tier", "inference_geo"} {
		forbidden := fixtureEnvelope(t, false, map[string]any{"nested": []any{map[string]any{field: "forbidden"}}})
		if _, err := (DirectGlobal{}).Reserve(forbidden); err == nil {
			t.Fatalf("%s must be forbidden in the request", field)
		}
	}
	valid := `"input_tokens":8,"output_tokens":12,"speed":"standard","cache_creation_input_tokens":0,"cache_read_input_tokens":0`
	for name, extra := range map[string]string{
		"cache_read":    `"cache_read_input_tokens":1000001`,
		"split_sum":     `"cache_creation":{"ephemeral_1h_input_tokens":1,"ephemeral_5m_input_tokens":0}`,
		"split_other":   `"cache_creation":{"ephemeral_1h_input_tokens":0,"ephemeral_5m_input_tokens":0,"other":0}`,
		"search":        `"server_tool_use":{"web_fetch_requests":0,"web_search_requests":1}`,
		"thinking":      `"output_tokens_details":{"thinking_tokens":13}`,
		"tier":          `"service_tier":"priority"`,
		"geo":           `"inference_geo":"us"`,
		"unknown_field": `"unknown_modifier":0`,
	} {
		if _, err := settleOf(standard, usageResponse(t, "{"+valid+","+extra+"}")); err == nil {
			t.Fatalf("%s must be refused", name)
		}
	}
	if _, err := settleOf(standard, usageResponse(t, `{"input_tokens":8,"output_tokens":12,"speed":"standard","cache_creation_input_tokens":null,"cache_read_input_tokens":0}`)); err == nil {
		t.Fatal("a null cache count must be refused")
	}
	details := usageResponse(t, `{"input_tokens":8,"output_tokens":12,"speed":"standard","cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens_details":{"thinking_tokens":12}}`)
	if got, err := settleOf(standard, details); err != nil || got != 272 {
		t.Fatalf("inclusive output is billed once: %d %v", got, err)
	}
}

func TestCacheReadsAndWritesArePricedAndReserveCoversTheWorstCase(t *testing.T) {
	standard, fast := fixtureEnvelope(t, false, "fixture"), fixtureEnvelope(t, true, "fixture")
	with := func(create, read string, detail string, speed string) core.Response {
		extra := ""
		if detail != "" {
			extra = `,"cache_creation":` + detail
		}
		return usageResponse(t, `{"input_tokens":100,"output_tokens":10,"speed":"`+speed+`","service_tier":"standard","inference_geo":"global","cache_creation_input_tokens":`+create+`,"cache_read_input_tokens":`+read+extra+`}`)
	}
	if got, err := settleOf(standard, with("1000", "2000", "", "standard")); err != nil || got != 6000 {
		t.Fatalf("%d %v", got, err)
	}
	if got, err := settleOf(standard, with("1000", "2000", `{"ephemeral_1h_input_tokens":0,"ephemeral_5m_input_tokens":1000}`, "standard")); err != nil || got != 6000 {
		t.Fatalf("%d %v", got, err)
	}
	if got, err := settleOf(standard, with("1000", "0", `{"ephemeral_1h_input_tokens":500,"ephemeral_5m_input_tokens":500}`, "standard")); err != nil || got != 400+2500+4000+200 {
		t.Fatalf("%d %v", got, err)
	}
	if _, err := settleOf(standard, with("1000", "0", `{"ephemeral_1h_input_tokens":1,"ephemeral_5m_input_tokens":1}`, "standard")); err == nil {
		t.Fatal("split not summing to the total must be refused")
	}
	if got, err := settleOf(fast, with("0", "2000", "", "fast")); err != nil || got != (100*40+2000*2+10*200)*2/10 {
		t.Fatalf("%d %v", got, err)
	}
}

func TestOnlyTheFiveMinuteEphemeralCacheControlIsAllowed(t *testing.T) {
	ok := fixtureEnvelope(t, false, map[string]any{"nested": []any{map[string]any{"cache_control": map[string]any{"type": "ephemeral"}}}})
	if _, err := (DirectGlobal{}).Reserve(ok); err != nil {
		t.Fatalf("%v", err)
	}
	long := fixtureEnvelope(t, false, map[string]any{"nested": []any{map[string]any{"cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"}}}})
	if _, err := (DirectGlobal{}).Reserve(long); err == nil {
		t.Fatal("a 1h cache_control needs a 1h bot")
	}
}

func TestFableQuotesCoverStandardFastAndItsDistinctCacheReadRate(t *testing.T) {
	for _, fast := range []bool{false, true} {
		env := envelopeOf(t, quoteOpts(config.APIBotFableModel, fast, 1024, false), "fixture", []core.Message{{Role: "user", Content: "fixture"}})
		q, err := DirectGlobal{}.Reserve(env)
		if err != nil || q.PricingVersion != "claude-fable-5-2-global-2026-11-13" {
			t.Fatalf("%v %v", q, err)
		}
		factor := int64(1)
		speed := "standard"
		if fast {
			factor, speed = 2, "fast"
		}
		if want := ((boundOf(t, env)*100+1024*400)*factor + 9) / 10; q.ReservedMicrousd != want {
			t.Fatalf("reserve %d want %d", q.ReservedMicrousd, want)
		}
		resp := usageResponse(t, `{"input_tokens":100,"output_tokens":10,"speed":"`+speed+`","cache_creation_input_tokens":1000,"cache_read_input_tokens":2000,"cache_creation":{"ephemeral_1h_input_tokens":500,"ephemeral_5m_input_tokens":500}}`)
		resp.Model = config.APIBotFableModel
		if got, err := settleOf(env, resp); err != nil || got != 14600*factor {
			t.Fatalf("settle %d %v", got, err)
		}
		resp.Model = config.APIBotModel
		if _, err := settleOf(env, resp); err == nil {
			t.Fatal("a mismatched model is never priced")
		}
	}
}

func TestFirstTurnWithoutPreviousUsageUsesTheLegacyFormula(t *testing.T) {
	env := fixtureEnvelope(t, false, "fixture")
	legacy := (boundOf(t, env)*50 + 1024*200 + 9) / 10
	if got := reserveOf(t, env); got != legacy {
		t.Fatalf("%d want %d", got, legacy)
	}
	invalid := fixtureEnvelope(t, false, "fixture")
	bad := usageResponse(t, `{"invalid":true}`)
	if got := reserveOf(t, invalid.WithPreviousResponse(&bad)); got != legacy {
		t.Fatalf("an unusable previous response must not change the reserve: %d", got)
	}
}

func prevStamp(t *testing.T, effort string, completedAt int64) core.Response {
	t.Helper()
	return usageResponse(t, `{"input_tokens":10,"cache_read_input_tokens":149990,"cache_creation_input_tokens":0,"output_tokens":100,"speed":"standard","effort":"`+effort+`","completed_at_ms":`+itoa(completedAt)+`}`)
}

func TestColdPrefixCacheReservesTheFullWritePrice(t *testing.T) {
	messages := []core.Message{
		{Role: "user", Content: strings.Repeat("x", 150_000)},
		{Role: "assistant", Content: "reply"},
		{Role: "user", Content: "next question"},
	}
	now := int64(1_700_000_000_000)
	d := DirectGlobal{Now: func() int64 { return now }}
	build := func(ttl1h bool, prev core.Response) *core.RequestEnvelope {
		return envelopeOf(t, quoteOpts(config.APIBotModel, false, 1024, ttl1h), "system", messages).WithPreviousResponse(&prev)
	}
	fullWrite := func(env *core.RequestEnvelope, write int64) int64 {
		bound := boundOf(t, env)
		if bound <= 150_000 {
			t.Fatalf("bound %d", bound)
		}
		return (bound*write + 1024*200 + 9) / 10
	}
	reserve := func(env *core.RequestEnvelope) int64 {
		q, err := d.Reserve(env)
		if err != nil {
			t.Fatal(err)
		}
		return q.ReservedMicrousd
	}
	warm := build(false, prevStamp(t, "high", now-60_000))
	if reserve(warm) >= fullWrite(warm, 50)/5 {
		t.Fatal("a reply one minute ago keeps the prefix at the read price")
	}
	idle := build(false, prevStamp(t, "high", now-6*60_000))
	if reserve(idle) < fullWrite(idle, 50) {
		t.Fatal("six idle minutes outlive the five minute TTL")
	}
	idle1hOK := build(true, prevStamp(t, "high", now-6*60_000))
	if reserve(idle1hOK) >= fullWrite(idle1hOK, 80)/5 {
		t.Fatal("six minutes is still warm under a 1h TTL")
	}
	idle1h := build(true, prevStamp(t, "high", now-61*60_000))
	if reserve(idle1h) < fullWrite(idle1h, 80) {
		t.Fatal("over an hour idle")
	}
	effort := build(false, prevStamp(t, "low", now-60_000))
	if reserve(effort) < fullWrite(effort, 50) {
		t.Fatal("effort changed")
	}
	other := prevStamp(t, "high", now-60_000)
	other.Model = config.APIBotFableModel
	modelChanged := build(false, other)
	if reserve(modelChanged) < fullWrite(modelChanged, 50) {
		t.Fatal("model changed")
	}
	unstamped := prevStamp(t, "high", 0)
	delete(unstamped.Usage.(map[string]any), CompletedAtKey)
	noStamp := build(false, unstamped)
	if reserve(noStamp) < fullWrite(noStamp, 50) {
		t.Fatal("an old checkpoint has no completion time")
	}
}

func TestTurnWithPreviousUsageReservesWithPrefixAndSettlesCleanly(t *testing.T) {
	now := int64(1_700_000_000_000)
	d := DirectGlobal{Now: func() int64 { return now }}
	prev := usageResponse(t, `{"input_tokens":2000,"cache_read_input_tokens":1000,"cache_creation_input_tokens":500,"output_tokens":200,"speed":"standard","effort":"high","completed_at_ms":`+itoa(now)+`}`)
	env := fixtureEnvelope(t, false, "fixture").WithPreviousResponse(&prev)
	bound := boundOf(t, env)
	prefix := int64(3500)
	if bound <= prefix {
		t.Fatalf("bound %d", bound)
	}
	inputBase := prefix*2 + (bound-prefix)*50
	want := ((inputBase*120+99)/100 + 1024*200 + 9) / 10
	q, err := d.Reserve(env)
	if err != nil || q.ReservedMicrousd != want {
		t.Fatalf("reserve %d want %d (%v)", q.ReservedMicrousd, want, err)
	}
	actual := usageResponse(t, `{"input_tokens":100,"cache_read_input_tokens":3500,"cache_creation_input_tokens":100,"output_tokens":150,"speed":"standard","service_tier":"standard","inference_geo":"global"}`)
	settled, err := d.Settle(env, actual)
	if err != nil || settled.EstimatedMicrousd >= q.ReservedMicrousd {
		t.Fatalf("settle %v %v", settled, err)
	}
}

func TestOneHourBotsMayCarryThe1hCacheControlAndReserveAtThe1hWriteRate(t *testing.T) {
	messages := []core.Message{{Role: "user", Content: "fixture"}}
	five := envelopeOf(t, quoteOpts(config.APIBotModel, false, 1024, false), "fixture", messages)
	hour := envelopeOf(t, quoteOpts(config.APIBotModel, false, 1024, true), "fixture", messages)
	q5, q1 := reserveOf(t, five), reserveOf(t, hour)
	if want := (boundOf(t, hour)*80 + 1024*200 + 9) / 10; q1 != want || q1 <= q5 {
		t.Fatalf("1h reserve %d want %d (5m %d)", q1, want, q5)
	}
	sneaky := envelopeOf(t, quoteOpts(config.APIBotModel, false, 1024, false), map[string]any{"c": map[string]any{"cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"}}}, messages)
	if _, err := (DirectGlobal{}).Reserve(sneaky); err == nil {
		t.Fatal("a 5m bot must not carry a 1h cache_control")
	}
	other := envelopeOf(t, quoteOpts(config.APIBotModel, false, 1024, true), map[string]any{"c": map[string]any{"cache_control": map[string]any{"type": "ephemeral", "ttl": "2h"}}}, messages)
	if _, err := (DirectGlobal{}).Reserve(other); err == nil {
		t.Fatal("an unknown TTL must be refused")
	}
}
