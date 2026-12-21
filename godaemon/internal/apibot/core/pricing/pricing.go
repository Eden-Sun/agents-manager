package pricing

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Error string

func (e Error) Error() string { return string(e) }

const (
	ErrInvalidRequest Error = "InvalidRequest"
	ErrUntrustedUsage Error = "UntrustedUsage"
)

const (
	InputMarginTokens uint64 = 8192
	MaxContextTokens  uint64 = 1_000_000
	CompletedAtKey           = "completed_at_ms"
	cacheTTLMarginMS  int64  = 30_000
)

type Rates struct {
	Input, Write5m, Write1h, Read, Output int64
	Version                               string
}

func RatesFor(model string) (Rates, error) {
	switch model {
	case "claude-opus-5-6":
		return Rates{Input: 40, Write5m: 50, Write1h: 80, Read: 2, Output: 200, Version: "claude-opus-5-6-global-2026-12-21"}, nil
	case "claude-opus-5-5":
		return Rates{Input: 40, Write5m: 50, Write1h: 80, Read: 2, Output: 200, Version: "claude-opus-5-5-global-2026-11-14"}, nil
	case "claude-fable-5-2":
		return Rates{Input: 80, Write5m: 100, Write1h: 160, Read: 2, Output: 400, Version: "claude-fable-5-2-global-2026-11-13"}, nil
	}
	return Rates{}, ErrInvalidRequest
}

func speedFactor(speed string) (int64, error) {
	switch speed {
	case "standard":
		return 1, nil
	case "fast":
		return 2, nil
	}
	return 0, ErrUntrustedUsage
}

func ToMicro(tenths int64) int64 {
	return (tenths + 9) / 10
}

func checkedAdd(a, b uint64) (uint64, bool) {
	s := a + b
	return s, s >= a
}

func checkedMulI64(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	p := a * b
	if p/b != a || (a == -1 && b == -1<<63) || (b == -1 && a == -1<<63) {
		return 0, false
	}
	return p, true
}

func checkedAddI64(a, b int64) (int64, bool) {
	s := a + b
	return s, !((b > 0 && s < a) || (b < 0 && s > a))
}

func asU64(v any) (uint64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(string(n), 10, 64)
	return u, err == nil
}

func asI64(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	return i, err == nil
}

func asStr(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func asObj(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func asArr(v any) ([]any, bool) {
	a, ok := v.([]any)
	return a, ok
}

func u64Or0(m map[string]any, key string) uint64 {
	n, _ := asU64(m[key])
	return n
}

func typeOf(v any) (string, bool) {
	m, ok := asObj(v)
	if !ok {
		return "", false
	}
	return asStr(m["type"])
}

func MediaAdjustedBytes(v any) (uint64, error) {
	var media uint64
	stripped, err := stripMediaAndCount(v, &media)
	if err != nil {
		return 0, err
	}
	raw, err := serdejson.MarshalSorted(stripped)
	if err != nil {
		return 0, ErrInvalidRequest
	}
	sum, ok := checkedAdd(uint64(len(raw)), media)
	if !ok {
		return 0, ErrInvalidRequest
	}
	return sum, nil
}

func stripMediaAndCount(v any, media *uint64) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = val
		}
		t, _ := asStr(x["type"])
		isImage := t == "image"
		isDoc := t == "document"
		if isImage || isDoc {
			if src, ok := asObj(x["source"]); ok {
				if st, _ := asStr(src["type"]); st == "base64" {
					var dataLen uint64
					if d, ok := asStr(src["data"]); ok {
						dataLen = uint64(len(d))
					}
					newSrc := make(map[string]any, len(src))
					for k, val := range src {
						newSrc[k] = val
					}
					newSrc["data"] = ""
					out["source"] = newSrc
					var allowance uint64
					if isImage {
						allowance = 8000
					} else {
						allowance = min(max(dataLen/20, 2000), 300000)
					}
					sum, ok := checkedAdd(*media, allowance)
					if !ok {
						return nil, ErrInvalidRequest
					}
					*media = sum
				}
			}
		}
		for k, val := range out {
			s, err := stripMediaAndCount(val, media)
			if err != nil {
				return nil, err
			}
			out[k] = s
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			s, err := stripMediaAndCount(item, media)
			if err != nil {
				return nil, err
			}
			out[i] = s
		}
		return out, nil
	}
	return v, nil
}

func previousUsagePrefix(resp *core.Response) (uint64, bool) {
	for _, b := range resp.Content {
		if t, _ := typeOf(b); t == "compaction" {
			return 0, false
		}
	}
	usage, ok := asObj(resp.Usage)
	if !ok {
		return 0, false
	}
	if items, ok := asArr(usage["iterations"]); ok {
		for _, it := range items {
			if t, _ := typeOf(it); t == "compaction" {
				return 0, false
			}
		}
	}
	input, ok := asU64(usage["input_tokens"])
	if !ok {
		return 0, false
	}
	sum, ok := checkedAdd(input, u64Or0(usage, "cache_creation_input_tokens"))
	if !ok {
		return 0, false
	}
	sum, ok = checkedAdd(sum, u64Or0(usage, "cache_read_input_tokens"))
	return sum, ok
}

func saturatingAdd(a, b uint64) uint64 {
	s, ok := checkedAdd(a, b)
	if !ok {
		return ^uint64(0)
	}
	return s
}

func InputTokenBound(body any, messages []core.Message, prev *core.Response) (uint64, error) {
	bytes, err := MediaAdjustedBytes(body)
	if err != nil {
		return 0, err
	}
	bodyBound, ok := checkedAdd(bytes, InputMarginTokens)
	if !ok {
		return 0, ErrInvalidRequest
	}
	bound := bodyBound
	if prev != nil {
		if prevTokens, ok := previousUsagePrefix(prev); ok {
			content := prev.Content
			if content == nil {
				content = []any{}
			}
			var prevContentBytes uint64
			if raw, err := serdejson.MarshalSorted(content); err == nil {
				prevContentBytes = uint64(len(raw))
			}
			var lastMsgBytes uint64
			if n := len(messages); n > 0 {
				lastMsgBytes, _ = MediaAdjustedBytes(messages[n-1].Content)
			}
			delta := saturatingAdd(prevContentBytes, lastMsgBytes)
			incremental := saturatingAdd(saturatingAdd(prevTokens, delta), InputMarginTokens)
			bound = min(bodyBound, incremental)
		}
	}
	return min(bound, MaxContextTokens), nil
}

func PrefixCacheWarm(prev *core.Response, options core.Options, nowMS int64) bool {
	usage, _ := asObj(prev.Usage)
	effort, effortOK := asStr(usage["effort"])
	completed, ok := asI64(usage[CompletedAtKey])
	if !ok {
		return false
	}
	ttl := int64(300_000)
	if options.CacheTTL1h {
		ttl = 3_600_000
	}
	age := nowMS - completed
	return prev.Model == options.Model && effortOK && effort == options.Effort && age >= 0 && age < ttl-cacheTTLMarginMS
}

func ReserveMicrousd(inputBound uint64, maxTokens uint32, speed string, rates Rates, previousPrefix *uint64, ttl1h bool, webSearch bool) (int64, error) {
	write := rates.Write5m
	if ttl1h {
		write = rates.Write1h
	}
	factor, err := speedFactor(speed)
	if err != nil {
		return 0, err
	}
	var inputTenths int64
	if previousPrefix != nil {
		prefix := min(*previousPrefix, inputBound)
		tail := satSub(inputBound, *previousPrefix)
		prefixCost, ok := mulI64(prefix, rates.Read)
		if !ok {
			return 0, ErrInvalidRequest
		}
		tailCost, ok := mulI64(tail, write)
		if !ok {
			return 0, ErrInvalidRequest
		}
		base, ok := checkedAddI64(prefixCost, tailCost)
		if !ok {
			return 0, ErrInvalidRequest
		}
		scaled, ok := checkedMulI64(base, 120)
		if !ok {
			return 0, ErrInvalidRequest
		}
		inputTenths = (scaled + 99) / 100
	} else {
		input, ok := mulI64(inputBound, write)
		if !ok {
			return 0, ErrInvalidRequest
		}
		inputTenths = input
	}
	outputTenths, ok := checkedMulI64(int64(maxTokens), rates.Output)
	if !ok {
		return 0, ErrInvalidRequest
	}
	total, ok := checkedAddI64(inputTenths, outputTenths)
	if !ok {
		return 0, ErrInvalidRequest
	}
	withFactor, ok := checkedMulI64(total, factor)
	if !ok {
		return 0, ErrInvalidRequest
	}
	var search int64
	if webSearch {
		search = 50_000
	}
	micro, ok := checkedAddI64(ToMicro(withFactor), search)
	if !ok {
		return 0, ErrInvalidRequest
	}
	return micro, nil
}

func satSub(a, b uint64) uint64 {
	if b > a {
		return 0
	}
	return a - b
}

func mulI64(n uint64, rate int64) (int64, bool) {
	if n > 1<<63-1 {
		return 0, false
	}
	return checkedMulI64(int64(n), rate)
}

type Progress struct {
	GeneratedChars      uint64
	OtherBytes          uint64
	InputTokens         uint64
	OutputTokens        uint64
	CacheReadTokens     uint64
	CacheCreationTokens uint64
	Speed               *string
}

func RunningCostMicrousd(model string, fast bool, ttl1h bool, p Progress) (int64, bool) {
	rates, err := RatesFor(model)
	if err != nil {
		return 0, false
	}
	var speed int64
	switch {
	case p.Speed != nil && *p.Speed == "fast":
		speed = 2
	case p.Speed != nil:
		speed = 1
	case fast:
		speed = 2
	default:
		speed = 1
	}
	estOut := (p.GeneratedChars + p.OtherBytes) / 3
	output := max(p.OutputTokens, estOut)
	write := rates.Write5m
	if ttl1h {
		write = rates.Write1h
	}
	terms := [...]struct {
		n    uint64
		rate int64
	}{{p.InputTokens, rates.Input}, {p.CacheReadTokens, rates.Read}, {p.CacheCreationTokens, write}, {output, rates.Output}}
	var tenths int64
	for _, t := range terms {
		prod, ok := mulI64(t.n, t.rate)
		if !ok {
			return 0, false
		}
		if tenths, ok = checkedAddI64(tenths, prod); !ok {
			return 0, false
		}
	}
	scaled, ok := checkedMulI64(tenths, speed)
	if !ok {
		return 0, false
	}
	return ToMicro(scaled), true
}

func equalsStrMap(v any, want map[string]string) bool {
	m, ok := asObj(v)
	if !ok || len(m) != len(want) {
		return false
	}
	for k, w := range want {
		if s, ok := asStr(m[k]); !ok || s != w {
			return false
		}
	}
	return true
}

var (
	ephemeral   = map[string]string{"type": "ephemeral"}
	ephemeral1h = map[string]string{"type": "ephemeral", "ttl": "1h"}
)

func Forbidden(value any, allow1h, allowSearch, allowFetch bool) bool {
	switch x := value.(type) {
	case map[string]any:
		for key, val := range x {
			if key == "cache_control" && !equalsStrMap(val, ephemeral) && !(allow1h && equalsStrMap(val, ephemeral1h)) {
				return true
			}
			switch key {
			case "service_tier", "inference_geo", "container":
				return true
			}
			if key == "type" {
				if s, ok := asStr(val); ok {
					switch {
					case strings.HasPrefix(s, "server_"):
						if !(allowSearch || allowFetch) {
							return true
						}
					case strings.HasPrefix(s, "web_search"):
						if !allowSearch {
							return true
						}
					case strings.HasPrefix(s, "web_fetch"):
						if !allowFetch {
							return true
						}
					}
				}
			}
			if Forbidden(val, allow1h, allowSearch, allowFetch) {
				return true
			}
		}
	case []any:
		for _, item := range x {
			if Forbidden(item, allow1h, allowSearch, allowFetch) {
				return true
			}
		}
	}
	return false
}

type Request struct {
	Body     any
	Messages []core.Message
	Previous *core.Response
	Options  core.Options
	Speed    string
}

func (r Request) InputTokenBound() (uint64, error) {
	return InputTokenBound(r.Body, r.Messages, r.Previous)
}

func debugValue(v any) string {
	switch x := v.(type) {
	case string:
		return "String(" + core.RustStrDebug(x) + ")"
	case json.Number:
		return "Number(" + string(x) + ")"
	case bool:
		return fmt.Sprintf("Bool(%t)", x)
	}
	return "Null"
}

func isAllowedKey(k string, allowed ...string) bool {
	for _, a := range allowed {
		if k == a {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func ClassifyUsageProblem(req Request, resp *core.Response) *string {
	problem := func(format string, args ...any) *string {
		s := fmt.Sprintf(format, args...)
		return &s
	}
	if resp.Model != req.Options.Model {
		return problem("回應模型與請求不符：%s != %s", resp.Model, req.Options.Model)
	}
	if _, err := RatesFor(req.Options.Model); err != nil {
		return problem("不支援的模型：%s", req.Options.Model)
	}
	usage, ok := asObj(resp.Usage)
	if !ok {
		return problem("用量欄位不是 JSON 物件")
	}
	for _, k := range sortedKeys(usage) {
		if !isAllowedKey(k, "input_tokens", "output_tokens", "speed", "cache_creation_input_tokens", "cache_read_input_tokens", "cache_creation", "server_tool_use", "output_tokens_details", "service_tier", "inference_geo", "iterations") {
			return problem("用量包含未支援的欄位：%s", k)
		}
	}
	input, ok := asU64(usage["input_tokens"])
	if !ok {
		return problem("用量缺少或無效的 input_tokens")
	}
	output, ok := asU64(usage["output_tokens"])
	if !ok {
		return problem("用量缺少或無效的 output_tokens")
	}
	speed, ok := asStr(usage["speed"])
	if !ok {
		return problem("用量缺少或無效的 speed")
	}
	if speed != "standard" && speed != "fast" {
		return problem("未知的 speed 設定：%s", speed)
	}
	if req.Speed == "standard" && speed != "standard" {
		return problem("請求為 standard 但回應 speed 非 standard")
	}

	items, hasItems := asArr(usage["iterations"])
	hasItems = hasItems && len(items) > 0
	countOf := func(key string) (uint64, bool) {
		if n, ok := asU64(usage[key]); ok {
			return n, true
		}
		return 0, hasItems
	}
	cacheCreation, ok := countOf("cache_creation_input_tokens")
	if !ok {
		return problem("用量缺少 cache_creation_input_tokens")
	}
	if _, ok := countOf("cache_read_input_tokens"); !ok {
		return problem("用量缺少 cache_read_input_tokens")
	}

	if !hasItems {
		if cc, present := usage["cache_creation"]; present && cc != nil {
			m, ok := asObj(cc)
			if !ok {
				return problem("cache_creation 細項不是 JSON 物件")
			}
			for k := range m {
				if !isAllowedKey(k, "ephemeral_1h_input_tokens", "ephemeral_5m_input_tokens") {
					return problem("cache_creation 細項包含未支援的鍵")
				}
			}
			h, ok := asU64(m["ephemeral_1h_input_tokens"])
			if !ok {
				return problem("cache_creation 細項缺少 ephemeral_1h_input_tokens")
			}
			f, ok := asU64(m["ephemeral_5m_input_tokens"])
			if !ok {
				return problem("cache_creation 細項缺少 ephemeral_5m_input_tokens")
			}
			if sum, ok := checkedAdd(h, f); !ok || sum != cacheCreation {
				return problem("cache_creation 細項總和 (%d+%d) 與 cache_creation_input_tokens (%d) 不符", h, f, cacheCreation)
			}
		}
	}

	if stu, present := usage["server_tool_use"]; present && stu != nil {
		m, ok := asObj(stu)
		if !ok {
			return problem("server_tool_use 不是物件")
		}
		for _, k := range sortedKeys(m) {
			if !isAllowedKey(k, "web_fetch_requests", "web_search_requests") {
				return problem("server_tool_use 包含額外欄位：%s", k)
			}
		}
		if n, present := m["web_search_requests"]; present {
			count, ok := asU64(n)
			switch {
			case ok && count > 0 && !req.Options.WebSearch:
				return problem("未啟用 web_search 但回報 web_search_requests: %d", count)
			case ok:
			default:
				return problem("server_tool_use.web_search_requests 不是非負整數")
			}
		} else {
			return problem("server_tool_use 缺少 web_search_requests")
		}
		if n, present := m["web_fetch_requests"]; present {
			count, ok := asU64(n)
			switch {
			case ok && count > 0 && !req.Options.WebFetch:
				return problem("未啟用 web_fetch 但回報 web_fetch_requests: %d", count)
			case ok:
			default:
				return problem("server_tool_use.web_fetch_requests 不是非負整數")
			}
		} else {
			return problem("server_tool_use 缺少 web_fetch_requests")
		}
	}

	if otd, present := usage["output_tokens_details"]; present && otd != nil {
		m, ok := asObj(otd)
		if !ok {
			return problem("output_tokens_details 不是物件")
		}
		if len(m) != 1 {
			return problem("output_tokens_details 包含未預期的鍵")
		}
		thinking, ok := asU64(m["thinking_tokens"])
		if !ok {
			return problem("output_tokens_details 缺少 thinking_tokens")
		}
		if thinking > output {
			return problem("thinking_tokens (%d) 超出 output_tokens (%d)", thinking, output)
		}
	}

	if st, present := usage["service_tier"]; present && st != nil {
		if s, ok := asStr(st); !ok || s != "standard" {
			return problem("service_tier 不是 standard: %s", debugValue(st))
		}
	}
	if ig, present := usage["inference_geo"]; present && ig != nil {
		if s, ok := asStr(ig); !ok || s != "global" {
			return problem("inference_geo 不是 global: %s", debugValue(ig))
		}
	}

	bound, err := req.InputTokenBound()
	if err != nil {
		return problem("無法計算請求 token 上限")
	}

	if hasItems {
		for idx, it := range items {
			obj, ok := asObj(it)
			if !ok {
				return problem("iteration [%d] 不是物件", idx)
			}
			kind, ok := asStr(obj["type"])
			if !ok {
				return problem("iteration [%d] 缺少 type", idx)
			}
			if kind != "message" && kind != "compaction" {
				return problem("iteration [%d] 類型不支援：%s", idx, kind)
			}
			iIn, ok := asU64(obj["input_tokens"])
			if !ok {
				return problem("iteration [%d] 缺少 input_tokens", idx)
			}
			iOut, ok := asU64(obj["output_tokens"])
			if !ok {
				return problem("iteration [%d] 缺少 output_tokens", idx)
			}
			iRead := u64Or0(obj, "cache_read_input_tokens")
			iWrite := u64Or0(obj, "cache_creation_input_tokens")
			total, ok := checkedAdd(iIn, iRead)
			if ok {
				total, ok = checkedAdd(total, iWrite)
			}
			if !ok {
				return problem("iteration [%d] token 總和溢位", idx)
			}
			if total > bound {
				return problem("iteration [%d] 輸入 token 總和 (%d) 超出上限 (%d)", idx, total, bound)
			}
			if kind == "message" && iOut > uint64(req.Options.MaxTokens) {
				return problem("iteration [%d] 輸出 token (%d) 超出 max_tokens (%d)", idx, iOut, req.Options.MaxTokens)
			}
			if cc, present := obj["cache_creation"]; present && cc != nil {
				m, ok := asObj(cc)
				if !ok {
					return problem("iteration [%d] cache_creation 不是物件", idx)
				}
				for k := range m {
					if !isAllowedKey(k, "ephemeral_1h_input_tokens", "ephemeral_5m_input_tokens") {
						return problem("iteration [%d] cache_creation 包含未支援的鍵", idx)
					}
				}
				h := u64Or0(m, "ephemeral_1h_input_tokens")
				f := u64Or0(m, "ephemeral_5m_input_tokens")
				if sum, ok := checkedAdd(h, f); !ok || sum != iWrite {
					return problem("iteration [%d] cache_creation 細項總和 (%d+%d) 與 cache_creation_input_tokens (%d) 不符", idx, h, f, iWrite)
				}
			}
		}
		return nil
	}

	totalInput, ok := checkedAdd(input, cacheCreation)
	if ok {
		totalInput, ok = checkedAdd(totalInput, u64Or0(usage, "cache_read_input_tokens"))
	}
	if !ok {
		return problem("輸入 token 總和溢位")
	}
	if totalInput > bound {
		return problem("輸入 token 總和 (%d) 超出上限 (%d)", totalInput, bound)
	}
	if output > uint64(req.Options.MaxTokens) {
		return problem("輸出 token (%d) 超出 max_tokens (%d)", output, req.Options.MaxTokens)
	}
	return nil
}
