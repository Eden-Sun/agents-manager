package pricing

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func expandRepeat(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 1 {
			if spec, ok := x["$repeat"].(map[string]any); ok {
				c, _ := asStr(spec["c"])
				n, _ := asU64(spec["n"])
				return strings.Repeat(c, int(n))
			}
		}
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = expandRepeat(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = expandRepeat(item)
		}
		return out
	}
	return v
}

func messagesFrom(t *testing.T, v any) []core.Message {
	t.Helper()
	items, _ := asArr(v)
	out := make([]core.Message, 0, len(items))
	for _, item := range items {
		m, ok := asObj(item)
		if !ok {
			t.Fatalf("message is not an object: %v", item)
		}
		role, _ := asStr(m["role"])
		out = append(out, core.Message{Role: role, Content: m["content"]})
	}
	return out
}

func respFrom(v any) *core.Response {
	m, ok := asObj(v)
	if !ok {
		return nil
	}
	id, _ := asStr(m["id"])
	model, _ := asStr(m["model"])
	stop, _ := asStr(m["stop_reason"])
	content, _ := asArr(m["content"])
	if content == nil {
		content = []any{}
	}
	return &core.Response{ID: id, Model: model, Content: content, StopReason: stop, Usage: m["usage"]}
}

func optionsFrom(v any) core.Options {
	m, _ := asObj(v)
	str := func(k string) string { s, _ := asStr(m[k]); return s }
	num := func(k string) uint32 { n, _ := asU64(m[k]); return uint32(n) }
	flag := func(k string) bool { b, _ := m[k].(bool); return b }
	return core.Options{
		Model:                      str("model"),
		Effort:                     str("effort"),
		Fast:                       flag("fast"),
		MaxTokens:                  num("max_tokens"),
		CompactAtInputTokens:       num("compact_at_input_tokens"),
		ClearToolUsesAtInputTokens: num("clear_tool_uses_at_input_tokens"),
		ClearToolUsesKeep:          num("clear_tool_uses_keep"),
		ClearToolUsesClearAtLeast:  num("clear_tool_uses_clear_at_least"),
		CacheTTL1h:                 flag("cache_ttl_1h"),
		WebSearch:                  flag("web_search"),
		WebFetch:                   flag("web_fetch"),
	}
}

func errValue(err error) any {
	return map[string]any{"err": err.Error()}
}

func runPricingCase(t *testing.T, fn string, in map[string]any) any {
	t.Helper()
	switch fn {
	case "to_micro":
		n, _ := asI64(in["_"])
		return ToMicro(n)
	case "speed_factor":
		s, _ := asStr(in["_"])
		n, err := speedFactor(s)
		if err != nil {
			return errValue(err)
		}
		return n
	case "rates":
		s, _ := asStr(in["_"])
		r, err := RatesFor(s)
		if err != nil {
			return errValue(err)
		}
		return map[string]any{"input": r.Input, "write_5m": r.Write5m, "write_1h": r.Write1h, "read": r.Read, "output": r.Output, "version": r.Version}
	case "media_adjusted_bytes":
		n, err := MediaAdjustedBytes(in["_"])
		if err != nil {
			return errValue(err)
		}
		return n
	case "input_token_bound":
		n, err := InputTokenBound(in["body"], messagesFrom(t, in["messages"]), respFrom(in["previous_response"]))
		if err != nil {
			return errValue(err)
		}
		return n
	case "previous_usage_prefix":
		n, ok := previousUsagePrefix(respFrom(in))
		if !ok {
			return nil
		}
		return n
	case "prefix_cache_warm":
		now, _ := asI64(in["now_ms"])
		return PrefixCacheWarm(respFrom(in["prev"]), optionsFrom(in["options"]), now)
	case "reserve_microusd":
		rates, err := RatesFor(in["model"].(string))
		if err != nil {
			return errValue(err)
		}
		bound, _ := asU64(in["input_bound"])
		maxTokens, _ := asU64(in["max_tokens"])
		speed, _ := asStr(in["speed"])
		var prefix *uint64
		if p, ok := asU64(in["previous_prefix"]); ok {
			prefix = &p
		}
		ttl, _ := in["ttl_1h"].(bool)
		web, _ := in["web_search"].(bool)
		n, err := ReserveMicrousd(bound, uint32(maxTokens), speed, rates, prefix, ttl, web)
		if err != nil {
			return errValue(err)
		}
		return n
	case "running_cost_microusd":
		p, _ := asObj(in["progress"])
		progress := Progress{
			GeneratedChars:      u64Or0(p, "generated_chars"),
			OtherBytes:          u64Or0(p, "other_bytes"),
			InputTokens:         u64Or0(p, "input_tokens"),
			OutputTokens:        u64Or0(p, "output_tokens"),
			CacheReadTokens:     u64Or0(p, "cache_read_tokens"),
			CacheCreationTokens: u64Or0(p, "cache_creation_tokens"),
		}
		if s, ok := asStr(p["speed"]); ok {
			progress.Speed = &s
		}
		model, _ := asStr(in["model"])
		fast, _ := in["fast"].(bool)
		ttl, _ := in["ttl_1h"].(bool)
		n, ok := RunningCostMicrousd(model, fast, ttl, progress)
		if !ok {
			return nil
		}
		return n
	case "forbidden":
		a1, _ := in["allow_1h"].(bool)
		as, _ := in["allow_search"].(bool)
		af, _ := in["allow_fetch"].(bool)
		return Forbidden(in["value"], a1, as, af)
	case "classify_usage_problem":
		r, _ := asObj(in["request"])
		speed, _ := asStr(r["speed"])
		req := Request{
			Body:     r["body"],
			Messages: messagesFrom(t, r["messages"]),
			Previous: respFrom(r["previous_response"]),
			Options:  optionsFrom(r["options"]),
			Speed:    speed,
		}
		resp := respFrom(in["response"])
		if p := ClassifyUsageProblem(req, resp); p != nil {
			return *p
		}
		return nil
	}
	t.Fatalf("unknown golden fn %q", fn)
	return nil
}

func TestRustGoldenPricing(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "pricing_golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	cases, _ := asArr(asMap(doc)["cases"])
	if len(cases) == 0 {
		t.Fatal("no golden cases")
	}
	for i, c := range cases {
		entry := asMap(c)
		fn, _ := asStr(entry["fn"])
		want, _ := asStr(entry["out"])
		expanded := expandRepeat(entry["in"])
		var input map[string]any
		switch fn {
		case "to_micro", "speed_factor", "rates", "media_adjusted_bytes":
			input = map[string]any{"_": expanded}
		default:
			input = asMap(expanded)
		}
		got := runPricingCase(t, fn, input)
		raw, err := serdejson.MarshalSorted(got)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != want {
			t.Fatalf("case %d %s input=%v\n got:  %s\n want: %s", i, fn, entry["in"], raw, want)
		}
	}
}

func asMap(v any) map[string]any {
	m, _ := asObj(v)
	return m
}
