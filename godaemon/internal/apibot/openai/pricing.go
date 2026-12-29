package openai

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

const InputMarginTokens uint64 = 8192

type PriceTable struct {
	Model           string
	EffectiveDate   string
	Input           uint64
	CacheRead       uint64
	CacheWrite      uint64
	CacheWrite12h   uint64
	Output          uint64
	LongContextOver uint64
	ContextWindow   uint64
}

var (
	GPT6Luna20261118 = PriceTable{
		Model:           "gpt-6-luna",
		EffectiveDate:   "2026-11-18",
		Input:           100_000,
		CacheRead:       10_000,
		CacheWrite:      125_000,
		CacheWrite12h:   250_000,
		Output:          500_000,
		LongContextOver: 272_000,
		ContextWindow:   1_050_000,
	}
	GPT62Astra20261119 = PriceTable{
		Model:           "gpt-6.2-astra",
		EffectiveDate:   "2026-11-19",
		Input:           8_000_000,
		CacheRead:       400_000,
		CacheWrite:      10_000_000,
		CacheWrite12h:   20_000_000,
		Output:          40_000_000,
		LongContextOver: 272_000,
		ContextWindow:   1_050_000,
	}
	GPT62Sol20261119 = PriceTable{
		Model:           "gpt-6.2-sol",
		EffectiveDate:   "2026-11-19",
		Input:           2_000_000,
		CacheRead:       100_000,
		CacheWrite:      2_500_000,
		CacheWrite12h:   5_000_000,
		Output:          10_000_000,
		LongContextOver: 272_000,
		ContextWindow:   1_050_000,
	}
	GPT63Astra20261229 = PriceTable{
		Model:           "gpt-6.3-astra",
		EffectiveDate:   "2026-12-29",
		Input:           8_000_000,
		CacheRead:       400_000,
		CacheWrite:      10_000_000,
		CacheWrite12h:   20_000_000,
		Output:          40_000_000,
		LongContextOver: 272_000,
		ContextWindow:   1_050_000,
	}
	GPT63Sol20261229 = PriceTable{
		Model:           "gpt-6.3-sol",
		EffectiveDate:   "2026-12-29",
		Input:           2_000_000,
		CacheRead:       100_000,
		CacheWrite:      2_500_000,
		CacheWrite12h:   5_000_000,
		Output:          10_000_000,
		LongContextOver: 272_000,
		ContextWindow:   1_050_000,
	}
)

var priceTables = []PriceTable{
	GPT6Luna20261118,
	GPT62Astra20261119,
	GPT62Sol20261119,
	GPT63Astra20261229,
	GPT63Sol20261229,
}

func FindPriceTable(model string) (*PriceTable, bool) {
	var best *PriceTable
	for i := range priceTables {
		t := &priceTables[i]
		if t.Model != model {
			continue
		}
		if best == nil || t.EffectiveDate > best.EffectiveDate {
			best = t
		}
	}
	if best == nil {
		return nil, false
	}
	return best, true
}

type Usage struct {
	InputTokens         uint64
	CachedTokens        uint64
	CacheWriteTokens    uint64
	CacheWrite12hTokens uint64
	OutputTokens        uint64
	ReasoningTokens     uint64
}

type UsageErrorKind int

const (
	UsageMissing UsageErrorKind = iota + 1
	UsageInconsistent
)

type UsageError struct {
	Kind    UsageErrorKind
	Message string
}

func (e *UsageError) Error() string {
	switch e.Kind {
	case UsageMissing:
		return "usage missing"
	case UsageInconsistent:
		return fmt.Sprintf("usage inconsistent: <len=%d>", len(e.Message))
	default:
		return "usage error"
	}
}

func (e UsageError) String() string {
	return fmt.Sprintf("UsageError { kind: %d, message_len: %d }", e.Kind, len(e.Message))
}

func (e UsageError) GoString() string { return "openai." + e.String() }

func (e UsageError) LogValue() slog.Value { return slog.StringValue(e.String()) }

func (t PriceTable) String() string {
	return fmt.Sprintf("PriceTable { model: %s, effective_date: %s, input: %d, cache_read: %d, cache_write: %d, cache_write_12h: %d, output: %d, long_context_over: %d, context_window: %d }",
		core.SafeLabel(t.Model), core.SafeLabel(t.EffectiveDate), t.Input, t.CacheRead, t.CacheWrite, t.CacheWrite12h, t.Output, t.LongContextOver, t.ContextWindow)
}

func (t PriceTable) GoString() string { return "openai." + t.String() }

func (t PriceTable) LogValue() slog.Value { return slog.StringValue(t.String()) }

func (e *UsageError) Is(target error) bool {
	o, ok := target.(*UsageError)
	return ok && e.Kind == o.Kind
}

func asUint64(v any) (uint64, bool) {
	switch x := v.(type) {
	case json.Number:
		u, err := strconv.ParseUint(x.String(), 10, 64)
		return u, err == nil
	case uint64:
		return x, true
	case uint:
		return uint64(x), true
	case uint32:
		return uint64(x), true
	case int64:
		if x < 0 {
			return 0, false
		}
		return uint64(x), true
	case int:
		if x < 0 {
			return 0, false
		}
		return uint64(x), true
	default:
		return 0, false
	}
}

func usageField(obj map[string]any, key string) (uint64, error) {
	if obj == nil {
		return 0, nil
	}
	v, ok := obj[key]
	if !ok || v == nil {
		return 0, nil
	}
	u, ok := asUint64(v)
	if !ok {
		return 0, &UsageError{Kind: UsageInconsistent, Message: key + " is not a non-negative integer"}
	}
	return u, nil
}

func ParseUsage(usage any) (Usage, error) {
	if usage == nil {
		return Usage{}, &UsageError{Kind: UsageMissing}
	}
	u, ok := usage.(map[string]any)
	if !ok {
		return Usage{}, &UsageError{Kind: UsageInconsistent, Message: "usage is not an object"}
	}
	inputTokens, ok := asUint64(u["input_tokens"])
	if !ok {
		return Usage{}, &UsageError{Kind: UsageInconsistent, Message: "input_tokens missing"}
	}
	outputTokens, ok := asUint64(u["output_tokens"])
	if !ok {
		return Usage{}, &UsageError{Kind: UsageInconsistent, Message: "output_tokens missing"}
	}
	inDetails, _ := u["input_tokens_details"].(map[string]any)
	outDetails, _ := u["output_tokens_details"].(map[string]any)

	cacheWriteTokens, err := usageField(inDetails, "cache_write_tokens")
	if err != nil {
		return Usage{}, err
	}

	var cacheWrite12hTokens uint64
	if inDetails != nil {
		if rawTTL, exists := inDetails["cache_write_tokens_details"]; exists && rawTTL != nil {
			byTTL, ok := rawTTL.(map[string]any)
			if !ok {
				return Usage{}, &UsageError{Kind: UsageInconsistent, Message: "cache_write_tokens_details is not an object"}
			}
			for k := range byTTL {
				if k != "ttl_30m_tokens" && k != "ttl_12h_tokens" {
					return Usage{}, &UsageError{Kind: UsageInconsistent, Message: "unknown cache-write lifetime"}
				}
			}
			w30, err := usageField(byTTL, "ttl_30m_tokens")
			if err != nil {
				return Usage{}, err
			}
			w12, err := usageField(byTTL, "ttl_12h_tokens")
			if err != nil {
				return Usage{}, err
			}
			if w30 > math.MaxUint64-w12 || w30+w12 != cacheWriteTokens {
				return Usage{}, &UsageError{Kind: UsageInconsistent, Message: "cache-write lifetimes do not sum to cache_write_tokens"}
			}
			cacheWrite12hTokens = w12
		}
	}

	cachedTokens, err := usageField(inDetails, "cached_tokens")
	if err != nil {
		return Usage{}, err
	}
	reasoningTokens, err := usageField(outDetails, "reasoning_tokens")
	if err != nil {
		return Usage{}, err
	}

	parsed := Usage{
		InputTokens:         inputTokens,
		CachedTokens:        cachedTokens,
		CacheWriteTokens:    cacheWriteTokens,
		CacheWrite12hTokens: cacheWrite12hTokens,
		OutputTokens:        outputTokens,
		ReasoningTokens:     reasoningTokens,
	}
	if parsed.CachedTokens > math.MaxUint64-parsed.CacheWriteTokens || parsed.CachedTokens+parsed.CacheWriteTokens > parsed.InputTokens {
		return Usage{}, &UsageError{Kind: UsageInconsistent, Message: "cached + cache-write tokens exceed input tokens"}
	}
	if parsed.ReasoningTokens > parsed.OutputTokens {
		return Usage{}, &UsageError{Kind: UsageInconsistent, Message: "reasoning tokens exceed output tokens"}
	}
	if total, ok := asUint64(u["total_tokens"]); ok {
		if inputTokens > math.MaxUint64-outputTokens || inputTokens+outputTokens != total {
			return Usage{}, &UsageError{Kind: UsageInconsistent, Message: "total_tokens does not equal input + output"}
		}
	}
	return parsed, nil
}

func (u Usage) OrdinaryInput() uint64 {
	return u.InputTokens - u.CachedTokens - u.CacheWriteTokens
}

func bigMulU64(a, b uint64) *big.Int {
	return new(big.Int).Mul(new(big.Int).SetUint64(a), new(big.Int).SetUint64(b))
}

func roundUpBig(input, output *big.Int, longContext bool) (uint64, bool) {
	var inHalves, outHalves int64 = 2, 2
	if longContext {
		inHalves, outHalves = 4, 3
	}
	halves := new(big.Int).Add(
		new(big.Int).Mul(input, big.NewInt(inHalves)),
		new(big.Int).Mul(output, big.NewInt(outHalves)),
	)
	denom := big.NewInt(2_000_000)
	halves.Add(halves, new(big.Int).Sub(denom, big.NewInt(1)))
	halves.Div(halves, denom)
	if !halves.IsUint64() {
		return 0, false
	}
	return halves.Uint64(), true
}

func CostMicrousd(table *PriceTable, usage Usage) (uint64, bool) {
	if table == nil {
		return 0, false
	}
	if usage.CacheWrite12hTokens > usage.CacheWriteTokens {
		return 0, false
	}
	writeDefault := usage.CacheWriteTokens - usage.CacheWrite12hTokens
	if usage.CachedTokens > usage.InputTokens {
		return 0, false
	}
	rem := usage.InputTokens - usage.CachedTokens
	if usage.CacheWriteTokens > rem {
		return 0, false
	}
	ordinary := rem - usage.CacheWriteTokens

	input := bigMulU64(ordinary, table.Input)
	input.Add(input, bigMulU64(usage.CachedTokens, table.CacheRead))
	input.Add(input, bigMulU64(writeDefault, table.CacheWrite))
	input.Add(input, bigMulU64(usage.CacheWrite12hTokens, table.CacheWrite12h))
	output := bigMulU64(usage.OutputTokens, table.Output)
	return roundUpBig(input, output, usage.InputTokens > table.LongContextOver)
}

func QuoteUpperBoundMicrousd(table *PriceTable, inputTokensBound, maxOutputTokens uint64) (uint64, bool) {
	if table == nil {
		return 0, false
	}
	top := max(table.Input, table.CacheRead, table.CacheWrite, table.CacheWrite12h)
	input := bigMulU64(inputTokensBound, top)
	output := bigMulU64(maxOutputTokens, table.Output)
	return roundUpBig(input, output, inputTokensBound > table.LongContextOver)
}

func IsStandardTier(serviceTier *string) bool {
	return serviceTier == nil || *serviceTier == "default"
}

type PriceErrorKind int

const (
	PriceUnknownModel PriceErrorKind = iota + 1
	PriceUnsupportedTier
	PriceInvalidRequest
	PriceOverflow
)

type PriceError struct {
	Kind PriceErrorKind
}

func (e *PriceError) Error() string {
	switch e.Kind {
	case PriceUnknownModel:
		return "unknown model"
	case PriceUnsupportedTier:
		return "unsupported service tier"
	case PriceInvalidRequest:
		return "invalid request"
	case PriceOverflow:
		return "price overflow"
	default:
		return "price error"
	}
}

func (e *PriceError) Is(target error) bool {
	o, ok := target.(*PriceError)
	return ok && e.Kind == o.Kind
}

func InputTokenBound(model string, wireBytes int) (uint64, error) {
	table, ok := FindPriceTable(model)
	if !ok {
		return 0, &PriceError{Kind: PriceUnknownModel}
	}
	if wireBytes < 0 {
		return 0, &PriceError{Kind: PriceOverflow}
	}
	wb := uint64(wireBytes)
	if wb > math.MaxUint64-InputMarginTokens {
		return 0, &PriceError{Kind: PriceOverflow}
	}
	bound := wb + InputMarginTokens
	if bound > table.ContextWindow {
		bound = table.ContextWindow
	}
	return bound, nil
}

func QuoteUpperBound(model string, inputTokensBound, maxOutputTokens uint64) (uint64, error) {
	table, ok := FindPriceTable(model)
	if !ok {
		return 0, &PriceError{Kind: PriceUnknownModel}
	}
	out, ok := QuoteUpperBoundMicrousd(table, inputTokensBound, maxOutputTokens)
	if !ok {
		return 0, &PriceError{Kind: PriceOverflow}
	}
	return out, nil
}

func QuoteRequest(req *Request) (uint64, error) {
	if req == nil {
		return 0, &PriceError{Kind: PriceInvalidRequest}
	}
	table, ok := FindPriceTable(req.Model)
	if !ok {
		return 0, &PriceError{Kind: PriceUnknownModel}
	}
	wire, err := req.Body()
	if err != nil {
		return 0, &PriceError{Kind: PriceInvalidRequest}
	}
	bound, err := InputTokenBound(table.Model, len(wire))
	if err != nil {
		return 0, err
	}
	return QuoteUpperBound(table.Model, bound, req.MaxOutputTokens)
}

func Settle(model string, usage Usage, serviceTier *string) (uint64, error) {
	table, ok := FindPriceTable(model)
	if !ok {
		return 0, &PriceError{Kind: PriceUnknownModel}
	}
	if !IsStandardTier(serviceTier) {
		return 0, &PriceError{Kind: PriceUnsupportedTier}
	}
	cost, ok := CostMicrousd(table, usage)
	if !ok {
		return 0, &PriceError{Kind: PriceOverflow}
	}
	return cost, nil
}
