package openai

import (
	"errors"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func usdStrToMicro(t *testing.T, s string) uint64 {
	t.Helper()
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > 6 {
		t.Fatalf("precision > 6 digits: %q", s)
	}
	for len(frac) < 6 {
		frac += "0"
	}
	w, err := strconv.ParseUint(whole, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	f, err := strconv.ParseUint(frac, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return w*1_000_000 + f
}

func TestThePriceTableMatchesTheDatedFixture(t *testing.T) {
	fixtures := []struct {
		model string
		file  string
	}{
		{"gpt-6-luna", "gpt-6-luna-pricing-2026-11-18.json"},
		{"gpt-6.2-astra", "gpt-6.2-astra-pricing-2026-11-19.json"},
		{"gpt-6.2-sol", "gpt-6.2-sol-pricing-2026-11-19.json"},
	}
	for _, f := range fixtures {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "daemon", "src", "api_bot", "openai", "fixtures", f.file))
		if err != nil {
			t.Fatal(err)
		}
		fixture, err := serdejson.DecodeAny(string(raw))
		if err != nil {
			t.Fatal(err)
		}
		p := memberValue(fixture, "per_million_tokens_usd")
		table, ok := FindPriceTable(f.model)
		if !ok {
			t.Fatalf("%s missing price table", f.model)
		}
		if got, _ := memberString(fixture, "model"); table.Model != got {
			t.Fatalf("model=%q want %q", table.Model, got)
		}
		if got, _ := memberString(fixture, "effective_date"); table.EffectiveDate != got {
			t.Fatalf("effective_date=%q want %q", table.EffectiveDate, got)
		}
		s, _ := memberString(p, "input")
		if table.Input != usdStrToMicro(t, s) {
			t.Fatalf("%s input mismatch", f.model)
		}
		s, _ = memberString(p, "cache_read")
		if table.CacheRead != usdStrToMicro(t, s) {
			t.Fatalf("%s cache_read mismatch", f.model)
		}
		s, _ = memberString(p, "cache_write_default")
		if table.CacheWrite != usdStrToMicro(t, s) {
			t.Fatalf("%s cache_write mismatch", f.model)
		}
		s, _ = memberString(p, "cache_write_12h")
		if table.CacheWrite12h != usdStrToMicro(t, s) {
			t.Fatalf("%s cache_write_12h mismatch", f.model)
		}
		s, _ = memberString(p, "output")
		if table.Output != usdStrToMicro(t, s) {
			t.Fatalf("%s output mismatch", f.model)
		}
		if table.CacheWrite12h*2 != table.Input*5 {
			t.Fatalf("%s 12h rate != 2.5x input", f.model)
		}
		if lco, ok := asUint64(pointerValue(fixture, "long_context", "over_input_tokens")); !ok || table.LongContextOver != lco {
			t.Fatalf("%s long_context mismatch", f.model)
		}
		if w, ok := asUint64(memberValue(fixture, "context_window")); ok && table.ContextWindow != w {
			t.Fatalf("%s context_window mismatch", f.model)
		}
		if table.ContextWindow != 1_050_000 {
			t.Fatalf("%s context_window=%d", f.model, table.ContextWindow)
		}
	}
	luna, _ := FindPriceTable("gpt-6-luna")
	if luna.Input != 100_000 || luna.CacheRead != 10_000 || luna.CacheWrite != 125_000 || luna.Output != 500_000 {
		t.Fatalf("luna=%+v", luna)
	}
	astra, _ := FindPriceTable("gpt-6.2-astra")
	if astra.Input != 8_000_000 || astra.CacheRead != 400_000 || astra.CacheWrite != 10_000_000 || astra.Output != 40_000_000 {
		t.Fatalf("astra=%+v", astra)
	}
	sol, _ := FindPriceTable("gpt-6.2-sol")
	if sol.Input != 2_000_000 || sol.CacheRead != 100_000 || sol.CacheWrite != 2_500_000 || sol.Output != 10_000_000 {
		t.Fatalf("sol=%+v", sol)
	}
	if _, ok := FindPriceTable("gpt-unknown"); ok {
		t.Fatal("expected unknown model to have no price table")
	}
}

func TestAstraAndSolSettleToTheExactMicroDollar(t *testing.T) {
	astra, _ := FindPriceTable("gpt-6.2-astra")
	sol, _ := FindPriceTable("gpt-6.2-sol")
	if got, ok := CostMicrousd(astra, Usage{InputTokens: 1000, OutputTokens: 100}); !ok || got != 12_000 {
		t.Fatalf("short astra=%d ok=%v", got, ok)
	}
	if got, ok := CostMicrousd(astra, Usage{InputTokens: 300_000, CachedTokens: 100_000, OutputTokens: 1000}); !ok || got != 3_340_000 {
		t.Fatalf("long astra=%d ok=%v", got, ok)
	}
	if got, ok := CostMicrousd(sol, Usage{InputTokens: 1000, CacheWriteTokens: 1000, CacheWrite12hTokens: 1000}); !ok || got != 5_000 {
		t.Fatalf("12h sol=%d ok=%v", got, ok)
	}
	if got, ok := CostMicrousd(astra, Usage{InputTokens: 2000, CachedTokens: 500, CacheWriteTokens: 500, CacheWrite12hTokens: 500, OutputTokens: 100}); !ok || got != 22_200 {
		t.Fatalf("mixed astra=%d ok=%v", got, ok)
	}
}

func lunaCost(t *testing.T, u map[string]any) uint64 {
	t.Helper()
	parsed, err := ParseUsage(u)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := CostMicrousd(&GPT6Luna20261118, parsed)
	if !ok {
		t.Fatal("CostMicrousd failed")
	}
	return c
}

func TestCostSplitsOrdinaryInputCacheReadCacheWriteAndOutput(t *testing.T) {
	u := usageJSON(10_000, 6_000, 1_000, 2_000, 1_500)
	parsed, err := ParseUsage(u)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.OrdinaryInput() != 3_000 {
		t.Fatalf("ordinary=%d", parsed.OrdinaryInput())
	}
	if got, ok := CostMicrousd(&GPT6Luna20261118, parsed); !ok || got != 1_485 {
		t.Fatalf("cost=%d ok=%v", got, ok)
	}
	if got := lunaCost(t, usageJSON(200_000, 0, 0, 0, 0)); got != 20_000 {
		t.Fatalf("200k input=%d", got)
	}
	if got := lunaCost(t, usageJSON(200_000, 200_000, 0, 0, 0)); got != 2_000 {
		t.Fatalf("200k cached=%d", got)
	}
	if got := lunaCost(t, usageJSON(200_000, 0, 200_000, 0, 0)); got != 25_000 {
		t.Fatalf("200k write=%d", got)
	}
	if got := lunaCost(t, usageJSON(0, 0, 0, 1_000_000, 0)); got != 500_000 {
		t.Fatalf("1M output=%d", got)
	}
}

func TestReasoningTokensAreAlreadyInsideOutputAndAreNotChargedAgain(t *testing.T) {
	with := lunaCost(t, usageJSON(2_000, 0, 0, 10_000, 9_000))
	without := lunaCost(t, usageJSON(2_000, 0, 0, 10_000, 0))
	if with != without || with != 5_200 {
		t.Fatalf("with=%d without=%d", with, without)
	}
}

func TestACheapShortTurnIsNeverRoundedDownToZero(t *testing.T) {
	if got := lunaCost(t, usageJSON(1, 0, 0, 0, 0)); got != 1 {
		t.Fatalf("1 input=%d", got)
	}
	if got := lunaCost(t, usageJSON(0, 0, 0, 1, 0)); got != 1 {
		t.Fatalf("1 output=%d", got)
	}
	if got := lunaCost(t, usageJSON(3, 0, 0, 2, 0)); got != 2 {
		t.Fatalf("3+2=%d", got)
	}
	if got := lunaCost(t, usageJSON(0, 0, 0, 0, 0)); got != 0 {
		t.Fatalf("0=%d", got)
	}
	if got := lunaCost(t, usageJSON(2, 1, 0, 0, 0)); got != 1 {
		t.Fatalf("2+1=%d", got)
	}
}

func TestInconsistentUsageIsRefusedInsteadOfPriced(t *testing.T) {
	bads := []any{
		usageJSON(100, 80, 40, 10, 0),
		usageJSON(100, 0, 0, 10, 11),
		map[string]any{"input_tokens": 10, "output_tokens": 5, "total_tokens": 99},
		map[string]any{"input_tokens": 10},
		map[string]any{"input_tokens": -1, "output_tokens": 5},
		"usage",
	}
	for _, bad := range bads {
		if _, err := ParseUsage(bad); !errors.Is(err, &UsageError{Kind: UsageInconsistent}) {
			t.Fatalf("bad=%v: expected UsageInconsistent, got %v", bad, err)
		}
	}
	min, err := ParseUsage(map[string]any{"input_tokens": 10, "output_tokens": 5})
	if err != nil {
		t.Fatal(err)
	}
	if min.OrdinaryInput() != 10 || min.CachedTokens != 0 || min.CacheWriteTokens != 0 {
		t.Fatalf("min=%+v", min)
	}
}

func TestCostArithmeticNeverWrapsAround(t *testing.T) {
	huge := Usage{InputTokens: math.MaxUint64, OutputTokens: math.MaxUint64}
	got, ok := CostMicrousd(&GPT6Luna20261118, huge)
	exact := new(big.Int).Add(
		new(big.Int).Mul(new(big.Int).SetUint64(math.MaxUint64), big.NewInt(100_000*4)),
		new(big.Int).Mul(new(big.Int).SetUint64(math.MaxUint64), big.NewInt(500_000*3)),
	)
	exact.Add(exact, big.NewInt(2_000_000-1))
	exact.Div(exact, big.NewInt(2_000_000))
	if exact.IsUint64() {
		if !ok || got != exact.Uint64() {
			t.Fatalf("got=(%d,%v) want=%d", got, ok, exact.Uint64())
		}
	} else if ok {
		t.Fatalf("expected overflow false, got %d", got)
	}
}

func usageWithTTL(input, cached, w30, w12, output uint64) map[string]any {
	u := usageJSON(input, cached, w30+w12, output, 0)
	u["input_tokens_details"].(map[string]any)["cache_write_tokens_details"] = map[string]any{
		"ttl_30m_tokens": w30,
		"ttl_12h_tokens": w12,
	}
	return u
}

func TestInputOver272KPricesTheWholeRequestAtTheLongContextRate(t *testing.T) {
	if got := lunaCost(t, usageJSON(272_000, 0, 0, 1_000, 0)); got != 27_200+500 {
		t.Fatalf("272k=%d", got)
	}
	if got := lunaCost(t, usageJSON(272_001, 0, 0, 1_000, 0)); got != 54_401+750 {
		t.Fatalf("272001=%d", got)
	}
	if got := lunaCost(t, usageJSON(300_000, 100_000, 0, 1_001, 0)); got != 42_751 {
		t.Fatalf("300k=%d", got)
	}
	if got := lunaCost(t, usageJSON(300_000, 0, 300_000, 0, 0)); got != 75_000 {
		t.Fatalf("300k write=%d", got)
	}
}

func TestTwelveHourCacheWritesArePricedSeparatelyAndLifetimesMustAddUp(t *testing.T) {
	u := usageWithTTL(12_000, 4_000, 3_000, 4_000, 500)
	parsed, err := ParseUsage(u)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.CacheWriteTokens != 7_000 || parsed.CacheWrite12hTokens != 4_000 || parsed.OrdinaryInput() != 1_000 {
		t.Fatalf("parsed=%+v", parsed)
	}
	if got, ok := CostMicrousd(&GPT6Luna20261118, parsed); !ok || got != 1_765 {
		t.Fatalf("got=%d ok=%v", got, ok)
	}
	if got := lunaCost(t, usageWithTTL(12_000, 4_000, 7_000, 0, 500)); got != 1_265 {
		t.Fatalf("all 30m=%d", got)
	}
	if got := lunaCost(t, usageJSON(12_000, 4_000, 7_000, 500, 0)); got != 1_265 {
		t.Fatalf("no details=%d", got)
	}

	off := usageWithTTL(12_000, 4_000, 3_000, 4_000, 500)
	off["input_tokens_details"].(map[string]any)["cache_write_tokens"] = 7_001
	off["total_tokens"] = 12_500

	unknown := usageWithTTL(12_000, 4_000, 3_000, 4_000, 500)
	unknown["input_tokens_details"].(map[string]any)["cache_write_tokens_details"].(map[string]any)["ttl_7d_tokens"] = 0

	notObject := usageJSON(12_000, 4_000, 7_000, 500, 0)
	notObject["input_tokens_details"].(map[string]any)["cache_write_tokens_details"] = 7_000

	for _, bad := range []map[string]any{off, unknown, notObject} {
		if _, err := ParseUsage(bad); !errors.Is(err, &UsageError{Kind: UsageInconsistent}) {
			t.Fatalf("bad=%v: expected UsageInconsistent, got %v", bad, err)
		}
	}
	broken := Usage{InputTokens: 10, CacheWriteTokens: 2, CacheWrite12hTokens: 3}
	if _, ok := CostMicrousd(&GPT6Luna20261118, broken); ok {
		t.Fatal("expected CostMicrousd false for broken 12h > write")
	}
}

func TestTheReservationQuoteIsAnUpperBoundOnAnySettlement(t *testing.T) {
	tbl := &GPT6Luna20261118
	quote := func(in, out uint64) uint64 {
		q, ok := QuoteUpperBoundMicrousd(tbl, in, out)
		if !ok {
			t.Fatalf("quote failed for %d,%d", in, out)
		}
		return q
	}
	cases := [][2]uint64{
		{1, 1},
		{9_000, 4_096},
		{272_000, 128_000},
		{272_001, 128_000},
		{1_050_000, 128_000},
	}
	for _, c := range cases {
		in, out := c[0], c[1]
		worst := lunaCost(t, usageWithTTL(in, 0, 0, in, out))
		q := quote(in, out)
		if q != worst {
			t.Fatalf("in=%d out=%d: quote=%d worst=%d", in, out, q, worst)
		}
		for _, cheaper := range []map[string]any{
			usageJSON(in, 0, 0, out, 0),
			usageJSON(in, in, 0, out, 0),
			usageJSON(in, 0, in, out/2, 0),
			usageJSON(in/2, 0, 0, out, 0),
		} {
			if lunaCost(t, cheaper) > q {
				t.Fatalf("cheaper exceeded quote for in=%d", in)
			}
		}
	}
	if quote(1, 0) != 1 || quote(0, 0) != 0 || quote(272_000, 0) != 68_000 || quote(272_001, 0) != 136_001 {
		t.Fatal("boundary quote mismatch")
	}
	if _, ok := QuoteUpperBoundMicrousd(tbl, math.MaxUint64, math.MaxUint64); ok {
		t.Fatal("expected overflow false for MaxUint64")
	}
}

func TestSettleRefusesUnknownModelsAndNonStandardTiers(t *testing.T) {
	u, err := ParseUsage(usageWithTTL(12_000, 4_000, 3_000, 4_000, 500))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Settle("gpt-6-luna", u, nil); err != nil || got != 1_765 {
		t.Fatalf("nil tier: got=(%d,%v)", got, err)
	}
	if got, err := Settle("gpt-6-luna", u, strPtr("default")); err != nil || got != 1_765 {
		t.Fatalf("default tier: got=(%d,%v)", got, err)
	}
	for _, tier := range []string{"flex", "priority", "fast", "auto", ""} {
		tr := tier
		if _, err := Settle("gpt-6-luna", u, &tr); !errors.Is(err, &PriceError{Kind: PriceUnsupportedTier}) {
			t.Fatalf("tier=%q: got %v", tier, err)
		}
	}
	if _, err := Settle("gpt-unknown", u, nil); !errors.Is(err, &PriceError{Kind: PriceUnknownModel}) {
		t.Fatalf("unknown model: got %v", err)
	}
	if _, err := Settle("gpt-6-luna-2026-11-01", u, nil); !errors.Is(err, &PriceError{Kind: PriceUnknownModel}) {
		t.Fatalf("snapshot model: got %v", err)
	}
	tiny, err := ParseUsage(usageJSON(7, 0, 0, 1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Settle("gpt-6-luna", tiny, nil); err != nil || got != 2 {
		t.Fatalf("tiny: got=(%d,%v)", got, err)
	}
	broken := Usage{InputTokens: 10, CachedTokens: 8, CacheWriteTokens: 8}
	if _, err := Settle("gpt-6-luna", broken, nil); !errors.Is(err, &PriceError{Kind: PriceOverflow}) {
		t.Fatalf("broken: got %v", err)
	}
	msg := messageItem("好")
	raw := sseEncode([]map[string]any{
		{"type": "response.completed", "response": map[string]any{
			"id":           "r",
			"status":       "completed",
			"service_tier": "priority",
			"output":       []any{msg},
			"usage":        usageJSON(10, 0, 0, 5, 0),
		}},
	})
	o, _, err := runAssemble(raw, 9)
	if err != nil {
		t.Fatal(err)
	}
	out := mustCompleted(t, o)
	if _, err := Settle("gpt-6-luna", out.Usage, out.ServiceTier); !errors.Is(err, &PriceError{Kind: PriceUnsupportedTier}) {
		t.Fatalf("priority tier settle: got %v", err)
	}
}

func TestQuoteRequestBoundsTheBytesThatAreActuallySent(t *testing.T) {
	req := lunaRequest([]InputItem{UserInput("hi")})
	wire, err := req.Body()
	if err != nil {
		t.Fatal(err)
	}
	bound, err := InputTokenBound("gpt-6-luna", len(wire))
	if err != nil {
		t.Fatal(err)
	}
	if bound != uint64(len(wire))+InputMarginTokens {
		t.Fatalf("bound=%d wire=%d", bound, len(wire))
	}
	quote, err := QuoteRequest(&req)
	if err != nil {
		t.Fatal(err)
	}
	wantQuote, err := QuoteUpperBound("gpt-6-luna", bound, 4096)
	if err != nil || quote != wantQuote {
		t.Fatalf("quote=%d want=%d err=%v", quote, wantQuote, err)
	}
	worst, err := ParseUsage(usageWithTTL(bound, 0, 0, bound, 4096))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Settle("gpt-6-luna", worst, nil); err != nil || got != quote {
		t.Fatalf("settle worst=%d quote=%d err=%v", got, quote, err)
	}
	longer := lunaRequest([]InputItem{UserInput(strings.Repeat("hi", 5_000))})
	if lq, err := QuoteRequest(&longer); err != nil || lq <= quote {
		t.Fatalf("longer quote=%d vs %d err=%v", lq, quote, err)
	}

	unknown := lunaRequest([]InputItem{UserInput("hi")})
	unknown.Model = "gpt-unknown"
	if _, err := QuoteRequest(&unknown); !errors.Is(err, &PriceError{Kind: PriceUnknownModel}) {
		t.Fatalf("unknown model: got %v", err)
	}
	badEffort := lunaRequest([]InputItem{UserInput("hi")})
	badEffort.Effort = strPtr("minimal")
	if _, err := QuoteRequest(&badEffort); !errors.Is(err, &PriceError{Kind: PriceInvalidRequest}) {
		t.Fatalf("bad effort: got %v", err)
	}
	orphan := lunaRequest([]InputItem{ToolOutputInput("nope", "x")})
	if _, err := QuoteRequest(&orphan); !errors.Is(err, &PriceError{Kind: PriceInvalidRequest}) {
		t.Fatalf("orphan: got %v", err)
	}
	bigReq := lunaRequest([]InputItem{UserInput(strings.Repeat("x", 1_050_000))})
	wantBig, _ := QuoteUpperBound("gpt-6-luna", 1_050_000, bigReq.MaxOutputTokens)
	if bq, err := QuoteRequest(&bigReq); err != nil || bq != wantBig {
		t.Fatalf("big quote=%d want=%d err=%v", bq, wantBig, err)
	}

	if b, err := InputTokenBound("gpt-6-luna", 1_050_000-8192); err != nil || b != 1_050_000 {
		t.Fatalf("exact cap: %d %v", b, err)
	}
	if b, err := InputTokenBound("gpt-6-luna", 1_050_000-8191); err != nil || b != 1_050_000 {
		t.Fatalf("over cap: %d %v", b, err)
	}
	if b, err := InputTokenBound("gpt-6-luna", 10_000_000); err != nil || b != 1_050_000 {
		t.Fatalf("huge cap: %d %v", b, err)
	}
	if b, err := InputTokenBound("gpt-6-luna", 100); err != nil || b != 100+8192 {
		t.Fatalf("small bound: %d %v", b, err)
	}
	if _, err := InputTokenBound("gpt-unknown", 1); !errors.Is(err, &PriceError{Kind: PriceUnknownModel}) {
		t.Fatalf("unknown InputTokenBound: %v", err)
	}
	if _, err := QuoteUpperBound("gpt-unknown", 1, 1); !errors.Is(err, &PriceError{Kind: PriceUnknownModel}) {
		t.Fatalf("unknown QuoteUpperBound: %v", err)
	}
	if _, err := QuoteUpperBound("gpt-6-luna", math.MaxUint64, math.MaxUint64); !errors.Is(err, &PriceError{Kind: PriceOverflow}) {
		t.Fatalf("overflow QuoteUpperBound: %v", err)
	}
	if q, err := QuoteUpperBound("gpt-6-luna", 272_001, 0); err != nil || q != 136_001 {
		t.Fatalf("272001 quote: %d %v", q, err)
	}
}
