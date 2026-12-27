package pricing

import (
	"encoding/json"
	"os"
	"path/filepath"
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
	return envelopeOf(t, quoteOpts(config.APIBotOpus55Model, fast, 1024, false), system, []core.Message{{Role: "user", Content: "fixture"}})
}

func usageResponse(t *testing.T, raw string) core.Response {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	return core.Response{ID: "fake", Model: config.APIBotOpus55Model, Content: []any{}, StopReason: "end_turn", Usage: v}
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
		resp.Model = config.APIBotOpus55Model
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
		return envelopeOf(t, quoteOpts(config.APIBotOpus55Model, false, 1024, ttl1h), "system", messages).WithPreviousResponse(&prev)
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
	five := envelopeOf(t, quoteOpts(config.APIBotOpus55Model, false, 1024, false), "fixture", messages)
	hour := envelopeOf(t, quoteOpts(config.APIBotOpus55Model, false, 1024, true), "fixture", messages)
	q5, q1 := reserveOf(t, five), reserveOf(t, hour)
	if want := (boundOf(t, hour)*80 + 1024*200 + 9) / 10; q1 != want || q1 <= q5 {
		t.Fatalf("1h reserve %d want %d (5m %d)", q1, want, q5)
	}
	sneaky := envelopeOf(t, quoteOpts(config.APIBotOpus55Model, false, 1024, false), map[string]any{"c": map[string]any{"cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"}}}, messages)
	if _, err := (DirectGlobal{}).Reserve(sneaky); err == nil {
		t.Fatal("a 5m bot must not carry a 1h cache_control")
	}
	other := envelopeOf(t, quoteOpts(config.APIBotOpus55Model, false, 1024, true), map[string]any{"c": map[string]any{"cache_control": map[string]any{"type": "ephemeral", "ttl": "2h"}}}, messages)
	if _, err := (DirectGlobal{}).Reserve(other); err == nil {
		t.Fatal("an unknown TTL must be refused")
	}
}

func TestOneHourSettleWithoutCacheCreationBreakdownUses1hWriteRate(t *testing.T) {
	messages := []core.Message{{Role: "user", Content: "fixture"}}
	hour := envelopeOf(t, quoteOpts(config.APIBotOpus55Model, false, 1024, true), "fixture", messages)
	five := envelopeOf(t, quoteOpts(config.APIBotOpus55Model, false, 1024, false), "fixture", messages)
	resp := usageResponse(t, `{"input_tokens":100,"cache_creation_input_tokens":1000,"cache_read_input_tokens":0,"output_tokens":50,"speed":"standard","service_tier":"standard","inference_geo":"global"}`)
	settled1h, err := (DirectGlobal{}).Settle(hour, resp)
	if err != nil {
		t.Fatalf("1h settle: %v", err)
	}
	want1h := ToMicro(100*40 + 1000*80 + 50*200)
	if settled1h.EstimatedMicrousd != want1h {
		t.Fatalf("1h settle without breakdown = %d, want %d", settled1h.EstimatedMicrousd, want1h)
	}
	settled5m, err := (DirectGlobal{}).Settle(five, resp)
	if err != nil {
		t.Fatalf("5m settle: %v", err)
	}
	want5m := ToMicro(100*40 + 1000*50 + 50*200)
	if settled5m.EstimatedMicrousd != want5m {
		t.Fatalf("5m settle without breakdown = %d, want %d", settled5m.EstimatedMicrousd, want5m)
	}
	splitResp := usageResponse(t, `{"input_tokens":100,"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_5m_input_tokens":400,"ephemeral_1h_input_tokens":600},"cache_read_input_tokens":0,"output_tokens":50,"speed":"standard","service_tier":"standard","inference_geo":"global"}`)
	settledSplit, err := (DirectGlobal{}).Settle(hour, splitResp)
	if err != nil {
		t.Fatalf("1h split settle: %v", err)
	}
	wantSplit := ToMicro(100*40 + 400*50 + 600*80 + 50*200)
	if settledSplit.EstimatedMicrousd != wantSplit {
		t.Fatalf("1h settle with breakdown = %d, want %d", settledSplit.EstimatedMicrousd, wantSplit)
	}
}

func TestLongSessionReserveIsMuchLowerThanTheLegacyFormula(t *testing.T) {
	now := int64(1_700_000_000_000)
	d := DirectGlobal{Now: func() int64 { return now }}
	messages := []core.Message{
		{Role: "user", Content: strings.Repeat("x", 60_000)},
		{Role: "assistant", Content: "reply"},
		{Role: "user", Content: "next question"},
	}
	env := envelopeOf(t, quoteOpts(config.APIBotOpus55Model, false, 1024, false), "system", messages)
	bound := boundOf(t, env)
	if bound <= 60_000 {
		t.Fatalf("bound %d", bound)
	}
	prev := usageResponse(t, `{"input_tokens":1000,"cache_read_input_tokens":59000,"cache_creation_input_tokens":0,"output_tokens":100,"speed":"standard","effort":"high","completed_at_ms":`+itoa(now)+`}`)
	env = env.WithPreviousResponse(&prev)
	legacy := (bound*50 + 1024*200 + 9) / 10
	q, err := d.Reserve(env)
	if err != nil || q.ReservedMicrousd >= legacy/2 {
		t.Fatalf("reserve %d should be far below legacy %d (%v)", q.ReservedMicrousd, legacy, err)
	}
	actual := usageResponse(t, `{"input_tokens":500,"cache_read_input_tokens":60000,"cache_creation_input_tokens":500,"output_tokens":200,"speed":"standard","service_tier":"standard","inference_geo":"global"}`)
	settled, err := d.Settle(env, actual)
	if err != nil || settled.EstimatedMicrousd >= q.ReservedMicrousd {
		t.Fatalf("settle %v %v", settled, err)
	}
}

func TestCompactionUsageShapeIsAcceptedBySettleAndFallsBackToFirstTurnReserve(t *testing.T) {
	env := fixtureEnvelope(t, false, "fixture")
	legacy := (boundOf(t, env)*50 + 1024*200 + 9) / 10
	compact := usageResponse(t, `{"input_tokens":100,"output_tokens":50,"speed":"standard","cache_creation_input_tokens":0,"cache_read_input_tokens":0,"service_tier":"standard","inference_geo":"global","iterations":[{"type":"compaction","input_tokens":4000,"cache_read_input_tokens":1000,"cache_creation_input_tokens":500,"output_tokens":300},{"type":"message","input_tokens":100,"output_tokens":50}]}`)
	compact.Content = []any{
		map[string]any{"type": "compaction", "content": "Summary of previous turns"},
		map[string]any{"type": "text", "text": "Continuing after compaction"},
	}
	got, err := settleOf(env, compact)
	if want := int64((14_000 + 160_000 + 2_000 + 25_000 + 60_000 + 9) / 10); err != nil || got != want {
		t.Fatalf("settle %d want %d (%v)", got, want, err)
	}
	if got := reserveOf(t, env.WithPreviousResponse(&compact)); got != legacy {
		t.Fatalf("a compacted previous response must fall back to the first-turn formula: %d want %d", got, legacy)
	}
}

const realCompactionUsage = `{"cache_creation":{"ephemeral_1h_input_tokens":0,"ephemeral_5m_input_tokens":130581},"cache_creation_input_tokens":4332,"cache_read_input_tokens":20653,"input_tokens":2,"output_tokens":533,"inference_geo":"global","service_tier":"standard","speed":"standard","iterations":[{"type":"compaction","cache_creation_input_tokens":130581,"input_tokens":38,"output_tokens":8192},{"type":"message","cache_creation_input_tokens":4332,"cache_read_input_tokens":20653,"input_tokens":2,"output_tokens":533}]}`

func fableCompactionOptions() core.Options {
	o := quoteOpts(config.APIBotFableModel, false, 32000, false)
	o.CompactAtInputTokens = 150_000
	return o
}

func TestRealCompactionUsageWithMismatchedTopLevelBreakdownIsPricedFromIterations(t *testing.T) {
	env := envelopeOf(t, fableCompactionOptions(), "s", []core.Message{{Role: "user", Content: strings.Repeat("x", 400_000)}})
	resp := usageResponse(t, realCompactionUsage)
	resp.Model = config.APIBotFableModel
	q, err := DirectGlobal{}.Settle(env, resp)
	if err != nil {
		t.Fatal(err)
	}
	tenths := int64(38*80 + 130_581*100 + 8192*400 + 2*80 + 4332*100 + 20_653*2 + 533*400)
	if q.EstimatedMicrousd != (tenths+9)/10 || q.EstimatedMicrousd < 1_600_000 || q.EstimatedMicrousd >= 1_800_000 {
		t.Fatalf("estimated %d", q.EstimatedMicrousd)
	}
}

func TestIterationEntriesAreEachValidated(t *testing.T) {
	env := envelopeOf(t, fableCompactionOptions(), "s", []core.Message{{Role: "user", Content: strings.Repeat("x", 400_000)}})
	for _, bad := range []string{
		`{"type":"mystery","input_tokens":1,"output_tokens":1}`,
		`{"type":"message","input_tokens":1}`,
		`{"type":"message","input_tokens":1,"output_tokens":99999}`,
		`{"type":"compaction","input_tokens":1,"output_tokens":1,"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":1}}`,
	} {
		raw := strings.Replace(realCompactionUsage, realCompactionUsage[strings.Index(realCompactionUsage, `"iterations":`):len(realCompactionUsage)-1], `"iterations":[`+bad+`]`, 1)
		resp := usageResponse(t, raw)
		resp.Model = config.APIBotFableModel
		if _, err := (DirectGlobal{}).Settle(env, resp); err == nil {
			t.Fatalf("%s must be refused", bad)
		}
	}
}

func TestOversizedTranscriptOver1MBytesWithCompactionIsPrunedAndQuoted(t *testing.T) {
	var messages []core.Message
	var oldBytes int
	for i := 0; i < 15; i++ {
		user := core.Message{Role: "user", Content: "old user prompt " + itoa(int64(i)) + ": " + strings.Repeat("A", 100_000)}
		assistant := core.Message{Role: "assistant", Content: []any{
			map[string]any{"type": "thinking", "thinking": "old thinking", "signature": "sig_" + itoa(int64(i))},
			map[string]any{"type": "text", "text": "old reply " + itoa(int64(i)) + ": " + strings.Repeat("B", 5_000)},
		}}
		messages = append(messages, user, assistant)
		for _, m := range []core.Message{user, assistant} {
			raw, _ := serdejson.MarshalSorted(m.Content)
			oldBytes += len(raw)
		}
	}
	if oldBytes <= 1_500_000 {
		t.Fatalf("old history %d bytes", oldBytes)
	}
	messages = append(messages,
		core.Message{Role: "assistant", Content: []any{
			map[string]any{"type": "thinking", "thinking": "pre-compact reasoning", "signature": "sig_pre"},
			map[string]any{"type": "compaction", "content": "Summary of 15 rounds of conversation"},
			map[string]any{"type": "thinking", "thinking": "post-compact reasoning", "signature": "sig_post"},
			map[string]any{"type": "text", "text": "Ready for next instruction."},
		}},
		core.Message{Role: "user", Content: "What should we do next?"},
	)
	env := envelopeOf(t, fableCompactionOptions(), "system", messages)
	if bound := boundOf(t, env); bound >= 50_000 {
		t.Fatalf("pruned bound %d", bound)
	}
	if q, err := (DirectGlobal{}).Reserve(env); err != nil || q.ReservedMicrousd <= 0 {
		t.Fatalf("%v %v", q, err)
	}
}

func TestOpusCacheReadIsTwentyCentsPerMillionAndTheVersionMoved(t *testing.T) {
	env := fixtureEnvelope(t, false, "fixture")
	usage := usageResponse(t, `{"input_tokens":100,"output_tokens":10,"speed":"standard","cache_creation_input_tokens":0,"cache_read_input_tokens":1000,"service_tier":"standard","inference_geo":"global"}`)
	if got, err := settleOf(env, usage); err != nil || got != 400+200+200 {
		t.Fatalf("%d %v", got, err)
	}
	if q, _ := (DirectGlobal{}).Reserve(env); q.PricingVersion != "claude-opus-5-5-global-2026-11-14" {
		t.Fatalf("version %s", q.PricingVersion)
	}
}

func TestTheWireBodyCarriesTheRightCacheControlForEachTTL(t *testing.T) {
	messages := []core.Message{{Role: "user", Content: "fixture"}}
	five := envelopeOf(t, quoteOpts(config.APIBotOpus55Model, false, 1024, false), "fixture", messages)
	hour := envelopeOf(t, quoteOpts(config.APIBotOpus55Model, false, 1024, true), "fixture", messages)
	fiveWire, hourWire := string(five.Wire()), string(hour.Wire())
	if !strings.Contains(fiveWire, `"cache_control":{"type":"ephemeral"}`) || strings.Contains(fiveWire, `"ttl"`) {
		t.Fatalf("5m wire %s", fiveWire)
	}
	if !strings.Contains(hourWire, `"cache_control":{"ttl":"1h","type":"ephemeral"}`) {
		t.Fatalf("1h wire %s", hourWire)
	}
	if b5, b1 := boundOf(t, five), boundOf(t, hour); b1 <= b5 || reserveOf(t, five) != (b5*50+1024*200+9)/10 {
		t.Fatalf("bounds %d %d", b5, b1)
	}
}

func TestServerToolUsePricingAndAuthorization(t *testing.T) {
	opts := quoteOpts(config.APIBotOpus55Model, false, 1024, false)
	messages := []core.Message{{Role: "user", Content: "search something"}}
	unauth := envelopeOf(t, opts, "sys", messages)
	prov := func(env *core.RequestEnvelope, resp core.Response) *string {
		body, _ := env.Body()
		return ClassifyUsageProblem(Request{Body: body, Messages: env.Messages(), Options: env.Options(), Speed: env.Speed()}, &resp)
	}
	mk := func(search, fetch int) core.Response {
		return usageResponse(t, `{"input_tokens":10,"output_tokens":10,"speed":"standard","cache_creation_input_tokens":0,"cache_read_input_tokens":0,"server_tool_use":{"web_search_requests":`+itoa(int64(search))+`,"web_fetch_requests":`+itoa(int64(fetch))+`},"service_tier":"standard","inference_geo":"global"}`)
	}
	if _, err := settleOf(unauth, mk(1, 0)); err == nil {
		t.Fatal("an unauthorized search must be refused")
	}
	if p := prov(unauth, mk(1, 0)); p == nil || !strings.Contains(*p, "未啟用 web_search") {
		t.Fatalf("%v", p)
	}
	if _, err := settleOf(unauth, mk(0, 1)); err == nil {
		t.Fatal("an unauthorized fetch must be refused")
	}
	if p := prov(unauth, mk(0, 1)); p == nil || !strings.Contains(*p, "未啟用 web_fetch") {
		t.Fatalf("%v", p)
	}
	opts.WebSearch, opts.WebFetch = true, true
	auth := envelopeOf(t, opts, "sys", messages)
	resp := usageResponse(t, `{"input_tokens":100,"output_tokens":20,"speed":"standard","cache_creation_input_tokens":0,"cache_read_input_tokens":0,"server_tool_use":{"web_search_requests":3,"web_fetch_requests":2},"service_tier":"standard","inference_geo":"global"}`)
	if got, err := settleOf(auth, resp); err != nil || got != 30_800 {
		t.Fatalf("settle %d %v", got, err)
	}
	if prov(auth, resp) != nil {
		t.Fatal("an authorized search is not a usage problem")
	}
}

func TestFixturesRegression(t *testing.T) {
	paths, err := filepath.Glob("testdata/real_*.json")
	if err != nil || len(paths) < 2 {
		t.Fatalf("fixtures %v %v", paths, err)
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		v, err := serdejson.DecodeAny(string(raw))
		if err != nil {
			t.Fatal(err)
		}
		fx := v.(map[string]any)
		name, _ := fx["name"].(string)
		expected, _ := fx["expected"].(string)
		model, _ := fx["model"].(string)
		ro, _ := fx["request_options"].(map[string]any)
		str := func(k, d string) string {
			if s, ok := ro[k].(string); ok {
				return s
			}
			return d
		}
		num := func(k string, d uint32) uint32 {
			if n, ok := asU64(ro[k]); ok {
				return uint32(n)
			}
			return d
		}
		flag := func(k string) bool { b, _ := ro[k].(bool); return b }
		opts := core.Options{
			Model: str("model", model), Effort: str("effort", "high"), Fast: flag("fast"), MaxTokens: num("max_tokens", 32000),
			CompactAtInputTokens: num("compact_at_input_tokens", 0), ClearToolUsesAtInputTokens: num("clear_tool_uses_at_input_tokens", 0),
			ClearToolUsesKeep: num("clear_tool_uses_keep", 3), ClearToolUsesClearAtLeast: num("clear_tool_uses_clear_at_least", 5000),
			CacheTTL1h: flag("cache_ttl_1h"), WebSearch: flag("web_search"), WebFetch: flag("web_fetch"),
		}
		rm := fx["response"].(map[string]any)
		usage, _ := rm["usage"].(map[string]any)
		content, _ := rm["content"].([]any)
		resp := core.Response{ID: rm["id"].(string), Model: rm["model"].(string), Content: content, StopReason: rm["stop_reason"].(string), Usage: usage}
		var messages []core.Message
		if raw, ok := fx["request_messages"].([]any); ok {
			for _, m := range raw {
				mm := m.(map[string]any)
				messages = append(messages, core.Message{Role: mm["role"].(string), Content: mm["content"]})
			}
		} else {
			var maxIter uint64
			if its, ok := usage["iterations"].([]any); ok {
				for _, it := range its {
					im, _ := it.(map[string]any)
					maxIter = max(maxIter, u64Or0(im, "input_tokens")+u64Or0(im, "cache_read_input_tokens")+u64Or0(im, "cache_creation_input_tokens"))
				}
			}
			top := u64Or0(usage, "input_tokens") + u64Or0(usage, "cache_read_input_tokens") + u64Or0(usage, "cache_creation_input_tokens")
			messages = []core.Message{{Role: "user", Content: strings.Repeat("x", int(max(max(maxIter, top)*3, 100)))}}
		}
		env := envelopeOf(t, opts, "fixture system", messages)
		_, quoteErr := DirectGlobal{}.Settle(env, resp)
		body, _ := env.Body()
		problem := ClassifyUsageProblem(Request{Body: body, Messages: env.Messages(), Options: env.Options(), Speed: env.Speed()}, &resp)
		switch expected {
		case "accepted":
			if quoteErr != nil || problem != nil {
				t.Fatalf("%s expected accepted: %v %v", name, quoteErr, problem)
			}
		case "rejected":
			if quoteErr == nil && problem == nil {
				t.Fatalf("%s expected rejected", name)
			}
			if sub, ok := fx["expected_reason_contains"].(string); ok {
				if problem == nil || !strings.Contains(*problem, sub) {
					t.Fatalf("%s expected reason containing %q, got %v", name, sub, problem)
				}
			}
		default:
			t.Fatalf("unknown expected outcome %q", expected)
		}
	}
}

func previousTurnEnvelope(t *testing.T) (*core.RequestEnvelope, core.Response) {
	t.Helper()
	messages := []core.Message{
		{Role: "user", Content: strings.Repeat("x", 60_000)},
		{Role: "assistant", Content: "reply"},
		{Role: "user", Content: "next question"},
	}
	prev := usageResponse(t, `{"input_tokens":1000,"cache_read_input_tokens":59000,"cache_creation_input_tokens":0,"output_tokens":100,"speed":"standard","effort":"high","completed_at_ms":1700000000000}`)
	prev.Content = []any{map[string]any{"type": "text", "text": "ok"}}
	return envelopeOf(t, quoteOpts(config.APIBotOpus55Model, false, 1024, false), "system", messages), prev
}

func TestTheIncrementalBoundUsesTheOriginalLastMessageNotTheCacheMarkedCopy(t *testing.T) {
	env, prev := previousTurnEnvelope(t)
	env = env.WithPreviousResponse(&prev)
	want := int64(60_000+29+15) + int64(InputMarginTokens)
	if got := boundOf(t, env); got != want {
		t.Fatalf("bound %d want %d", got, want)
	}
	last := env.Messages()
	if got := last[len(last)-1].Content; got != "next question" {
		t.Fatalf("the stored message must be the caller's, got %v", got)
	}
}

func TestReserveAndSettleWithAPreviousResponseMatchTheRustNumbers(t *testing.T) {
	env, prev := previousTurnEnvelope(t)
	env = env.WithPreviousResponse(&prev)
	d := DirectGlobal{Now: func() int64 { return 1_700_000_001_000 }}
	tail := int64(44) + int64(InputMarginTokens)
	wantReserve := ((60_000*2+tail*50)*120+99)/100 + 1024*200
	wantReserve = (wantReserve + 9) / 10
	q, err := d.Reserve(env)
	if err != nil || q.ReservedMicrousd != wantReserve {
		t.Fatalf("reserve %d want %d (%v)", q.ReservedMicrousd, wantReserve, err)
	}
	actual := usageResponse(t, `{"input_tokens":500,"cache_read_input_tokens":60000,"cache_creation_input_tokens":500,"output_tokens":200,"speed":"standard","service_tier":"standard","inference_geo":"global"}`)
	settled, err := d.Settle(env, actual)
	if want := int64((500*40 + 60_000*2 + 500*50 + 200*200 + 9) / 10); err != nil || settled.EstimatedMicrousd != want {
		t.Fatalf("settle %d want %d (%v)", settled.EstimatedMicrousd, want, err)
	}
	if settled.EstimatedMicrousd >= q.ReservedMicrousd {
		t.Fatal("the settle must stay under the reservation")
	}
}

func TestMutatingTheCallersValuesNeverChangesTheEnvelope(t *testing.T) {
	_, prev := previousTurnEnvelope(t)
	messages := []core.Message{{Role: "user", Content: map[string]any{"k": "v"}}}
	env := envelopeOf(t, quoteOpts(config.APIBotOpus55Model, false, 1024, false), "system", messages)
	messages[0].Content.(map[string]any)["k"] = "changed"
	if env.Messages()[0].Content.(map[string]any)["k"] != "v" {
		t.Fatal("the envelope must own a deep copy of the messages")
	}
	env.Messages()[0].Content.(map[string]any)["k"] = "changed"
	if env.Messages()[0].Content.(map[string]any)["k"] != "v" {
		t.Fatal("Messages() must return a copy")
	}
	bound := boundOf(t, env)
	withPrev := env.WithPreviousResponse(&prev)
	prev.Content[0].(map[string]any)["text"] = strings.Repeat("big", 1000)
	prev.Usage.(map[string]any)["input_tokens"] = json.Number("999999")
	got := withPrev.PreviousResponse()
	if got.Content[0].(map[string]any)["text"] != "ok" || got.Usage.(map[string]any)["input_tokens"] != json.Number("1000") {
		t.Fatalf("the envelope must own a deep copy of the previous response: %v", got)
	}
	got.Content[0].(map[string]any)["text"] = "mutated"
	if withPrev.PreviousResponse().Content[0].(map[string]any)["text"] != "ok" {
		t.Fatal("PreviousResponse() must return a copy")
	}
	if boundOf(t, env) != bound || env.PreviousResponse() != nil {
		t.Fatal("the original envelope is unchanged")
	}
}
