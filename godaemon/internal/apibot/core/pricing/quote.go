package pricing

import (
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

type DirectGlobal struct {
	Now func() int64
}

var _ core.QuoteProvider = DirectGlobal{}

func (d DirectGlobal) nowMS() int64 {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now().UnixMilli()
}

func requestOf(env *core.RequestEnvelope) (Request, error) {
	body, err := env.Body()
	if err != nil {
		return Request{}, ErrInvalidRequest
	}
	speed := env.Speed()
	return Request{Body: body, Messages: env.Messages(), Previous: env.PreviousResponse(), Options: env.Options(), Speed: speed}, nil
}

func quoteInvalid() error { return &core.QuoteError{Kind: core.QuoteInvalidRequest} }

func quoteUntrusted() error { return &core.QuoteError{Kind: core.QuoteUntrustedUsage} }

func (d DirectGlobal) Reserve(request core.QuotedRequest) (core.ReservationQuote, error) {
	env, err := core.RequestEnvelopeOf(request)
	if err != nil {
		return core.ReservationQuote{}, err
	}
	req, err := requestOf(env)
	if err != nil {
		return core.ReservationQuote{}, quoteInvalid()
	}
	opts := env.Options()
	if Forbidden(req.Body, opts.CacheTTL1h, opts.WebSearch, opts.WebFetch) {
		return core.ReservationQuote{}, quoteInvalid()
	}
	rates, err := RatesFor(opts.Model)
	if err != nil {
		return core.ReservationQuote{}, quoteInvalid()
	}
	var prefix *uint64
	if prev := env.PreviousResponse(); prev != nil && PrefixCacheWarm(prev, opts, d.nowMS()) {
		if p, ok := previousUsagePrefix(prev); ok {
			prefix = &p
		}
	}
	bound, err := req.InputTokenBound()
	if err != nil {
		return core.ReservationQuote{}, quoteInvalid()
	}
	reserved, err := ReserveMicrousd(bound, opts.MaxTokens, env.Speed(), rates, prefix, opts.CacheTTL1h, opts.WebSearch)
	if err != nil {
		return core.ReservationQuote{}, quoteInvalid()
	}
	return core.ReservationQuote{ReservedMicrousd: reserved, PricingVersion: rates.Version}, nil
}

var settleUsageKeys = []string{"input_tokens", "output_tokens", "speed", "cache_creation_input_tokens", "cache_read_input_tokens", "cache_creation", "server_tool_use", "output_tokens_details", "service_tier", "inference_geo", "iterations", "effort", "auto_lowered_effort", "completed_at_ms"}

func cacheSplit(m map[string]any, total uint64) (w5, w1 uint64, ok bool) {
	for k := range m {
		if k != "ephemeral_1h_input_tokens" && k != "ephemeral_5m_input_tokens" {
			return 0, 0, false
		}
	}
	h, okH := asU64(m["ephemeral_1h_input_tokens"])
	f, okF := asU64(m["ephemeral_5m_input_tokens"])
	if !okH || !okF {
		return 0, 0, false
	}
	sum, ok := checkedAdd(h, f)
	if !ok || sum != total {
		return 0, 0, false
	}
	return f, h, true
}

func costOf(pairs [][2]int64) (int64, bool) {
	var acc int64
	for _, p := range pairs {
		if p[0] < 0 {
			return 0, false
		}
		n, ok := checkedMulI64(p[0], p[1])
		if !ok {
			return 0, false
		}
		if acc, ok = checkedAddI64(acc, n); !ok {
			return 0, false
		}
	}
	return acc, true
}

func u2i(v uint64) (int64, bool) {
	if v > 1<<63-1 {
		return 0, false
	}
	return int64(v), true
}

func neutralMetadata(usage map[string]any, key, accepted string) bool {
	v, present := usage[key]
	if !present || v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && s == accepted
}

func (d DirectGlobal) Settle(request core.QuotedRequest, response core.Response) (core.UsageQuote, error) {
	env, err := core.RequestEnvelopeOf(request)
	if err != nil {
		return core.UsageQuote{}, err
	}
	if _, err := d.Reserve(env); err != nil {
		return core.UsageQuote{}, err
	}
	opts := env.Options()
	rates, err := RatesFor(opts.Model)
	if err != nil {
		return core.UsageQuote{}, quoteInvalid()
	}
	if response.Model != opts.Model {
		return core.UsageQuote{}, quoteUntrusted()
	}
	usage, ok := asObj(response.Usage)
	if !ok {
		return core.UsageQuote{}, quoteUntrusted()
	}
	for k := range usage {
		if !isAllowedKey(k, settleUsageKeys...) {
			return core.UsageQuote{}, quoteUntrusted()
		}
	}
	input, okIn := asU64(usage["input_tokens"])
	output, okOut := asU64(usage["output_tokens"])
	speed, okSpeed := asStr(usage["speed"])
	if !okIn || !okOut || !okSpeed {
		return core.UsageQuote{}, quoteUntrusted()
	}
	var iterItems []any
	if a, ok := asArr(usage["iterations"]); ok && len(a) > 0 {
		iterItems = a
	}
	count := func(key string) (uint64, bool) {
		if n, ok := asU64(usage[key]); ok {
			return n, true
		}
		if iterItems != nil {
			return 0, true
		}
		return 0, false
	}
	cacheCreation, ok1 := count("cache_creation_input_tokens")
	cacheRead, ok2 := count("cache_read_input_tokens")
	if !ok1 || !ok2 {
		return core.UsageQuote{}, quoteUntrusted()
	}
	var write5m, write1h uint64
	switch cc := usage["cache_creation"].(type) {
	case nil:
		if iterItems == nil {
			if opts.CacheTTL1h {
				write1h = cacheCreation
			} else {
				write5m = cacheCreation
			}
		}
	case map[string]any:
		if iterItems == nil {
			w5, w1, ok := cacheSplit(cc, cacheCreation)
			if !ok {
				return core.UsageQuote{}, quoteUntrusted()
			}
			write5m, write1h = w5, w1
		}
	default:
		if iterItems == nil {
			return core.UsageQuote{}, quoteUntrusted()
		}
	}
	serverToolOK := true
	switch st := usage["server_tool_use"].(type) {
	case nil:
	case map[string]any:
		for k := range st {
			if k != "web_fetch_requests" && k != "web_search_requests" {
				serverToolOK = false
			}
		}
		s, okS := asU64(st["web_search_requests"])
		f, okF := asU64(st["web_fetch_requests"])
		serverToolOK = serverToolOK && okS && okF && (s == 0 || opts.WebSearch) && (f == 0 || opts.WebFetch)
	default:
		serverToolOK = false
	}
	detailsOK := true
	switch dt := usage["output_tokens_details"].(type) {
	case nil:
	case map[string]any:
		n, okN := asU64(dt["thinking_tokens"])
		detailsOK = len(dt) == 1 && okN && n <= output
	default:
		detailsOK = false
	}
	iterationsOK := true
	switch it := usage["iterations"].(type) {
	case nil:
	case []any:
		for _, item := range it {
			if _, ok := asObj(item); !ok {
				iterationsOK = false
			}
		}
	default:
		iterationsOK = false
	}
	metadataOK := serverToolOK && detailsOK && iterationsOK && neutralMetadata(usage, "service_tier", "standard") && neutralMetadata(usage, "inference_geo", "global") && !(env.Speed() == "standard" && speed != "standard")
	if speed != "standard" && speed != "fast" {
		return core.UsageQuote{}, quoteUntrusted()
	}
	factor, _ := speedFactor(speed)
	bound, err := requestBound(env)
	if err != nil {
		return core.UsageQuote{}, quoteInvalid()
	}
	var tenths int64
	if iterItems != nil {
		if !metadataOK {
			return core.UsageQuote{}, quoteUntrusted()
		}
		var acc int64
		for _, raw := range iterItems {
			it, _ := asObj(raw)
			kind, _ := asStr(it["type"])
			if kind != "message" && kind != "compaction" {
				return core.UsageQuote{}, quoteUntrusted()
			}
			field := func(k string, required bool) (uint64, bool) {
				v, present := it[k]
				if (!present || v == nil) && !required {
					return 0, true
				}
				return asU64(v)
			}
			iIn, a := field("input_tokens", true)
			iOut, b := field("output_tokens", true)
			iRead, c := field("cache_read_input_tokens", false)
			iWrite, e := field("cache_creation_input_tokens", false)
			if !a || !b || !c || !e {
				return core.UsageQuote{}, quoteUntrusted()
			}
			total, okT := checkedAdd(iIn, iRead)
			if okT {
				total, okT = checkedAdd(total, iWrite)
			}
			if !okT || total > bound || (kind == "message" && iOut > uint64(opts.MaxTokens)) {
				return core.UsageQuote{}, quoteUntrusted()
			}
			var w5, w1 uint64
			switch cc := it["cache_creation"].(type) {
			case nil:
				if opts.CacheTTL1h {
					w1 = iWrite
				} else {
					w5 = iWrite
				}
			case map[string]any:
				var ok bool
				w5, w1, ok = cacheSplit(cc, iWrite)
				if !ok {
					return core.UsageQuote{}, quoteUntrusted()
				}
			default:
				return core.UsageQuote{}, quoteUntrusted()
			}
			partCost, ok := tokenCost(rates, iIn, w5, w1, iRead, iOut)
			if !ok {
				return core.UsageQuote{}, quoteUntrusted()
			}
			if acc, ok = checkedAddI64(acc, partCost); !ok {
				return core.UsageQuote{}, quoteUntrusted()
			}
		}
		var ok bool
		if tenths, ok = checkedMulI64(acc, factor); !ok {
			return core.UsageQuote{}, quoteUntrusted()
		}
	} else {
		total, okT := checkedAdd(input, cacheCreation)
		if okT {
			total, okT = checkedAdd(total, cacheRead)
		}
		if !okT || total > bound || output > uint64(opts.MaxTokens) || !metadataOK {
			return core.UsageQuote{}, quoteUntrusted()
		}
		cost, ok := tokenCost(rates, input, write5m, write1h, cacheRead, output)
		if !ok {
			return core.UsageQuote{}, quoteUntrusted()
		}
		if tenths, ok = checkedMulI64(cost, factor); !ok {
			return core.UsageQuote{}, quoteUntrusted()
		}
	}
	var searchFee int64
	if st, ok := asObj(usage["server_tool_use"]); ok {
		if n, ok := asU64(st["web_search_requests"]); ok {
			searchFee = int64(n) * 10_000
		}
	}
	micro, ok := checkedAddI64(ToMicro(tenths), searchFee)
	if !ok {
		return core.UsageQuote{}, quoteUntrusted()
	}
	actual := speed
	return core.UsageQuote{EstimatedMicrousd: micro, ActualSpeed: &actual}, nil
}

func requestBound(env *core.RequestEnvelope) (uint64, error) {
	req, err := requestOf(env)
	if err != nil {
		return 0, err
	}
	return req.InputTokenBound()
}

func tokenCost(rates Rates, input, w5, w1, read, output uint64) (int64, bool) {
	vals := [5]uint64{input, w5, w1, read, output}
	rs := [5]int64{rates.Input, rates.Write5m, rates.Write1h, rates.Read, rates.Output}
	pairs := make([][2]int64, 0, 5)
	for i := range vals {
		n, ok := u2i(vals[i])
		if !ok {
			return 0, false
		}
		pairs = append(pairs, [2]int64{n, rs[i]})
	}
	return costOf(pairs)
}
