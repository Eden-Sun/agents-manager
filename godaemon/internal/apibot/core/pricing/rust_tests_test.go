package pricing

import (
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const probeNow int64 = 1_700_000_000_000

func mustRates(t *testing.T, model string) Rates {
	t.Helper()
	r, err := RatesFor(model)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func mustDecode(t *testing.T, raw string) any {
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		panic(err)
	}
	return v
}

func usageResp(model string, usage string) *core.Response {
	return &core.Response{ID: "fake", Model: model, Content: []any{}, StopReason: "end_turn", Usage: mustDecode(nil, usage)}
}

func smallBody() map[string]any {
	return map[string]any{"system": "s", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
}

func smallMessages() []core.Message {
	return []core.Message{{Role: "user", Content: "hi"}}
}

func TestRustRunningCostUsesReportedUsageAndCharEstimate(t *testing.T) {
	model := "claude-opus-5-5"
	p := Progress{InputTokens: 1000, CacheReadTokens: 2000, CacheCreationTokens: 500, OutputTokens: 10, GeneratedChars: 3000}
	if n, ok := RunningCostMicrousd(model, false, false, p); !ok || n != 26900 {
		t.Fatalf("standard: %d %v", n, ok)
	}
	if n, ok := RunningCostMicrousd(model, true, false, p); !ok || n != 53800 {
		t.Fatalf("fast bot: %d %v", n, ok)
	}
	fastSpeed := "fast"
	pf := p
	pf.Speed = &fastSpeed
	if n, ok := RunningCostMicrousd(model, false, false, pf); !ok || n != 53800 {
		t.Fatalf("fast speed: %d %v", n, ok)
	}
	big := p
	big.OutputTokens = 5000
	if n, ok := RunningCostMicrousd(model, false, false, big); !ok || n != (1000*40+2000*2+500*50+5000*200+9)/10 {
		t.Fatalf("big output: %d %v", n, ok)
	}
	if _, ok := RunningCostMicrousd("unknown-model", false, false, Progress{}); ok {
		t.Fatal("unknown model must not price")
	}
}

func TestRustFirstTurnWithoutPreviousUsageUsesLegacyFormula(t *testing.T) {
	opus := mustRates(t, "claude-opus-5-5")
	bound, err := InputTokenBound(smallBody(), smallMessages(), nil)
	if err != nil {
		t.Fatal(err)
	}
	legacy := (int64(bound)*50 + 1024*200 + 9) / 10
	got, err := ReserveMicrousd(bound, 1024, "standard", opus, nil, false, false)
	if err != nil || got != legacy {
		t.Fatalf("reserve %d %v, want %d", got, err, legacy)
	}
	invalid := &core.Response{Usage: mustDecode(t, `{"invalid": true}`)}
	bound2, err := InputTokenBound(smallBody(), smallMessages(), invalid)
	if err != nil || bound2 != bound {
		t.Fatalf("invalid prev bound %d %v, want %d", bound2, err, bound)
	}
}

func TestRustTurnWithPreviousUsageReservesWithPrefix(t *testing.T) {
	opus := mustRates(t, "claude-opus-5-5")
	prev := usageResp("claude-opus-5-5", `{"input_tokens":2000,"cache_read_input_tokens":1000,"cache_creation_input_tokens":500,"output_tokens":200,"speed":"standard","effort":"high"}`)
	bound, err := InputTokenBound(smallBody(), smallMessages(), prev)
	if err != nil {
		t.Fatal(err)
	}
	prefix := uint64(3500)
	if bound <= prefix {
		t.Fatalf("bound %d must exceed prefix", bound)
	}
	inputBase := int64(prefix)*2 + int64(bound-prefix)*50
	expected := (((inputBase*120 + 99) / 100) + 1024*200 + 9) / 10
	got, err := ReserveMicrousd(bound, 1024, "standard", opus, &prefix, false, false)
	if err != nil || got != expected {
		t.Fatalf("reserve %d %v, want %d", got, err, expected)
	}
}

func TestRustPrefixCacheWarmDecidesColdPrefix(t *testing.T) {
	mk := func(effort string, completed int64, model string) *core.Response {
		return usageResp(model, `{"input_tokens":10,"cache_read_input_tokens":149990,"cache_creation_input_tokens":0,"output_tokens":100,"speed":"standard","effort":"`+effort+`","completed_at_ms":`+itoa(completed)+`}`)
	}
	opts := func(ttl1h bool, effort string) core.Options {
		return core.Options{Model: "claude-opus-5-5", Effort: effort, MaxTokens: 1024, CacheTTL1h: ttl1h}
	}
	cases := []struct {
		name string
		prev *core.Response
		opt  core.Options
		want bool
	}{
		{"one minute ago is warm", mk("high", probeNow-60_000, "claude-opus-5-5"), opts(false, "high"), true},
		{"six minutes past 5m TTL is cold", mk("high", probeNow-6*60_000, "claude-opus-5-5"), opts(false, "high"), false},
		{"six minutes is warm under 1h TTL", mk("high", probeNow-6*60_000, "claude-opus-5-5"), opts(true, "high"), true},
		{"61 minutes is cold under 1h TTL", mk("high", probeNow-61*60_000, "claude-opus-5-5"), opts(true, "high"), false},
		{"effort changed is cold", mk("low", probeNow-60_000, "claude-opus-5-5"), opts(false, "high"), false},
		{"model changed is cold", mk("high", probeNow-60_000, "claude-fable-5-2"), opts(false, "high"), false},
		{"unstamped checkpoint is cold", usageResp("claude-opus-5-5", `{"input_tokens":10,"effort":"high"}`), opts(false, "high"), false},
		{"boundary 270000 ms is cold", mk("high", probeNow-270_000, "claude-opus-5-5"), opts(false, "high"), false},
		{"269999 ms is warm", mk("high", probeNow-269_999, "claude-opus-5-5"), opts(false, "high"), true},
		{"clock went backwards is cold", mk("high", probeNow+1, "claude-opus-5-5"), opts(false, "high"), false},
	}
	for _, c := range cases {
		if got := PrefixCacheWarm(c.prev, c.opt, probeNow); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestRustLongSessionReserveIsMuchLowerThanLegacy(t *testing.T) {
	opus := mustRates(t, "claude-opus-5-5")
	body := map[string]any{"system": "system", "messages": []any{
		map[string]any{"role": "user", "content": strings.Repeat("x", 60_000)},
		map[string]any{"role": "assistant", "content": "reply"},
		map[string]any{"role": "user", "content": "next question"},
	}}
	msgs := []core.Message{
		{Role: "user", Content: strings.Repeat("x", 60_000)},
		{Role: "assistant", Content: "reply"},
		{Role: "user", Content: "next question"},
	}
	prev := usageResp("claude-opus-5-5", `{"input_tokens":1000,"cache_read_input_tokens":59000,"cache_creation_input_tokens":0,"output_tokens":100,"speed":"standard","effort":"high","completed_at_ms":`+itoa(probeNow)+`}`)
	bound, err := InputTokenBound(body, msgs, nil)
	if err != nil || bound <= 60_000 {
		t.Fatalf("bound %d %v", bound, err)
	}
	legacy := (int64(bound)*50 + 1024*200 + 9) / 10
	prefix := uint64(60_000)
	if !PrefixCacheWarm(prev, core.Options{Model: "claude-opus-5-5", Effort: "high"}, probeNow) {
		t.Fatal("prev must be warm")
	}
	newReserve, err := ReserveMicrousd(bound, 1024, "standard", opus, &prefix, false, false)
	if err != nil || newReserve >= legacy/2 {
		t.Fatalf("new %d legacy %d %v", newReserve, legacy, err)
	}
}

func TestRustOneHourBotReservesAtOneHourWriteRate(t *testing.T) {
	opus := mustRates(t, "claude-opus-5-5")
	bound, err := InputTokenBound(smallBody(), smallMessages(), nil)
	if err != nil {
		t.Fatal(err)
	}
	q5, _ := ReserveMicrousd(bound, 1024, "standard", opus, nil, false, false)
	q1, _ := ReserveMicrousd(bound, 1024, "standard", opus, nil, true, false)
	if q5 != (int64(bound)*50+1024*200+9)/10 || q1 != (int64(bound)*80+1024*200+9)/10 {
		t.Fatalf("5m %d 1h %d", q5, q1)
	}
	if !Forbidden(mustDecode(t, `{"nested":[{"cache_control":{"type":"ephemeral","ttl":"1h"}}]}`), false, false, false) {
		t.Fatal("1h cache_control must be forbidden when the bot is 5m")
	}
	if !Forbidden(mustDecode(t, `{"nested":[{"cache_control":{"type":"ephemeral","ttl":"24h"}}]}`), true, false, false) {
		t.Fatal("other ttl must be forbidden")
	}
	if Forbidden(mustDecode(t, `{"cache_control":{"ttl":"1h","type":"ephemeral"}}`), true, false, false) {
		t.Fatal("1h cache_control must pass for a 1h bot")
	}
}

func TestRustOnlyFiveMinuteEphemeralCacheControlIsAllowed(t *testing.T) {
	if Forbidden(mustDecode(t, `{"nested":[{"cache_control":{"type":"ephemeral"}}]}`), false, false, false) {
		t.Fatal("5m ephemeral must pass")
	}
	if !Forbidden(mustDecode(t, `{"nested":[{"cache_control":{"type":"ephemeral","ttl":"1h"}}]}`), false, false, false) {
		t.Fatal("1h must be forbidden")
	}
}

func TestRustFableQuotesCoverStandardFastAndDistinctCacheReadRate(t *testing.T) {
	fable := mustRates(t, "claude-fable-5-2")
	if fable.Version != "claude-fable-5-2-global-2026-11-13" || fable.Read != 2 || fable.Output != 400 {
		t.Fatalf("fable rates %+v", fable)
	}
	bound, err := InputTokenBound(smallBody(), smallMessages(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, speed := range []struct {
		name   string
		factor int64
	}{{"standard", 1}, {"fast", 2}} {
		got, err := ReserveMicrousd(bound, 1024, speed.name, fable, nil, false, false)
		want := ((int64(bound)*100+1024*400)*speed.factor + 9) / 10
		if err != nil || got != want {
			t.Fatalf("%s: got %d %v want %d", speed.name, got, err, want)
		}
	}
}

func TestRustOpusVersionMovedAndUnknownModelRejected(t *testing.T) {
	if r := mustRates(t, "claude-opus-5-5"); r.Version != "claude-opus-5-5-global-2026-11-14" || r.Read != 2 {
		t.Fatalf("opus rates %+v", r)
	}
	if _, err := RatesFor("claude-haiku-5-5"); err != ErrInvalidRequest {
		t.Fatalf("unknown model err %v", err)
	}
}

func TestRustSpeedFactorRejectsUnknownSpeed(t *testing.T) {
	if n, err := speedFactor("standard"); err != nil || n != 1 {
		t.Fatalf("standard %d %v", n, err)
	}
	if n, err := speedFactor("fast"); err != nil || n != 2 {
		t.Fatalf("fast %d %v", n, err)
	}
	if _, err := speedFactor("bogus"); err != ErrUntrustedUsage {
		t.Fatalf("bogus err %v", err)
	}
}

func TestRustServerToolUseAuthorizationClassifies(t *testing.T) {
	unauth := Request{Body: smallBody(), Messages: smallMessages(), Options: core.Options{Model: "claude-opus-5-5", MaxTokens: 1024}, Speed: "standard"}
	search := usageResp("claude-opus-5-5", `{"input_tokens":10,"output_tokens":10,"speed":"standard","cache_creation_input_tokens":0,"cache_read_input_tokens":0,"server_tool_use":{"web_search_requests":1,"web_fetch_requests":0},"service_tier":"standard","inference_geo":"global"}`)
	if p := ClassifyUsageProblem(unauth, search); p == nil || !strings.Contains(*p, "未啟用 web_search") {
		t.Fatalf("search problem %v", p)
	}
	fetch := usageResp("claude-opus-5-5", `{"input_tokens":10,"output_tokens":10,"speed":"standard","cache_creation_input_tokens":0,"cache_read_input_tokens":0,"server_tool_use":{"web_search_requests":0,"web_fetch_requests":1},"service_tier":"standard","inference_geo":"global"}`)
	if p := ClassifyUsageProblem(unauth, fetch); p == nil || !strings.Contains(*p, "未啟用 web_fetch") {
		t.Fatalf("fetch problem %v", p)
	}
	auth := Request{Body: smallBody(), Messages: smallMessages(), Options: core.Options{Model: "claude-opus-5-5", MaxTokens: 1024, WebSearch: true, WebFetch: true}, Speed: "standard"}
	both := usageResp("claude-opus-5-5", `{"input_tokens":100,"output_tokens":20,"speed":"standard","cache_creation_input_tokens":0,"cache_read_input_tokens":0,"server_tool_use":{"web_search_requests":3,"web_fetch_requests":2},"service_tier":"standard","inference_geo":"global"}`)
	if p := ClassifyUsageProblem(auth, both); p != nil {
		t.Fatalf("authorized usage rejected: %s", *p)
	}
}

func TestRustAttachmentMediaTokenBoundCalculation(t *testing.T) {
	img := strings.Repeat("A", 4_000_000)
	imgBody := map[string]any{"system": "sys", "messages": []any{map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": img}},
		map[string]any{"type": "text", "text": "請看這張圖片"},
	}}}}
	imgMsgs := []core.Message{{Role: "user", Content: []any{
		map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": img}},
		map[string]any{"type": "text", "text": "請看這張圖片"},
	}}}
	bound, err := InputTokenBound(imgBody, imgMsgs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bound >= 50_000 || bound < 8000+InputMarginTokens {
		t.Fatalf("image bound %d", bound)
	}
	pdf := strings.Repeat("B", 5_300_000)
	pdfBody := map[string]any{"system": "sys", "messages": []any{map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "document", "source": map[string]any{"type": "base64", "media_type": "application/pdf", "data": pdf}},
		map[string]any{"type": "text", "text": "請總結這份 PDF"},
	}}}}
	pdfMsgs := []core.Message{{Role: "user", Content: []any{
		map[string]any{"type": "document", "source": map[string]any{"type": "base64", "media_type": "application/pdf", "data": pdf}},
		map[string]any{"type": "text", "text": "請總結這份 PDF"},
	}}}
	pdfBound, err := InputTokenBound(pdfBody, pdfMsgs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pdfBound >= MaxContextTokens || pdfBound < 200_000 {
		t.Fatalf("pdf bound %d", pdfBound)
	}
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}
