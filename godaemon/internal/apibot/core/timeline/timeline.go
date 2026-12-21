package timeline

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type OpenAIPrice struct {
	Input, CacheWrite, CacheRead, Output, LongContextOver uint64
}

type PriceLookup func(model string) (OpenAIPrice, bool)

type Attempt struct {
	ID             string
	SessionID      *string
	Ordinal        int64
	RequestedSpeed string
	ActualSpeed    *string
	State          string
	UsageRaw       *string
	ReservedMicro  int64
	EstimatedMicro *int64
	CreatedAt      string
	FinishedAt     *string
}

type Turn struct {
	BotID        string
	TurnID       string
	Status       string
	CreatedAt    string
	CompletedAt  *string
	StartError   *string
	Model        string
	BotFast      bool
	CacheTTLSecs int64
	DurationMS   *uint64
	Attempts     []Attempt
	Checkpoint   any
}

type rates struct {
	input, write5m, write1h, read, output float64
}

func modelRates(model string) rates {
	if model == "claude-fable-5-2" {
		return rates{input: 80.0, write5m: 100.0, write1h: 160.0, read: 2.0, output: 400.0}
	}
	return rates{input: 40.0, write5m: 50.0, write1h: 80.0, read: 2.0, output: 200.0}
}

func unit(microusdPerMtok uint64) float64 {
	return float64(microusdPerMtok) / 100_000.0
}

func asObj(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func asArr(v any) ([]any, bool) {
	a, ok := v.([]any)
	return a, ok
}

func asStr(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func asU64(v any) (uint64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(string(n), 10, 64)
	return u, err == nil
}

func asBool(v any) (bool, bool) {
	b, ok := v.(bool)
	return b, ok
}

func has(m map[string]any, key string) bool {
	_, ok := m[key]
	return ok
}

func strOr(v any, def string) string {
	if s, ok := asStr(v); ok {
		return s
	}
	return def
}

func u64Or(v any, def uint64) uint64 {
	if n, ok := asU64(v); ok {
		return n
	}
	return def
}

func parseDeltaMS(finished, created string) *uint64 {
	f, ok1 := rstime.ParseRFC3339(finished)
	c, ok2 := rstime.ParseRFC3339(created)
	if !ok1 || !ok2 {
		return nil
	}
	fs, fn := f.Split()
	cs, cn := c.Split()
	ns := (fs-cs)*1_000_000_000 + int64(fn-cn)
	ms := ns / 1_000_000
	if ms < 0 {
		return nil
	}
	u := uint64(ms)
	return &u
}

func fl(n uint64) float64 {
	return float64(n)
}

func mulF(a, b float64) float64 {
	return float64(a * b)
}

func optU64(p *uint64) any {
	if p == nil {
		return nil
	}
	return *p
}

func optStr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func Build(t Turn, lookup PriceLookup) map[string]any {
	var table OpenAIPrice
	var hasTable bool
	if lookup != nil {
		table, hasTable = lookup(t.Model)
	}
	var r rates
	if hasTable {
		r = rates{
			input:   unit(table.Input),
			write5m: unit(table.CacheWrite),
			write1h: unit(table.CacheWrite),
			read:    unit(table.CacheRead),
			output:  unit(table.Output),
		}
	} else {
		r = modelRates(t.Model)
	}
	isTTL1h := t.CacheTTLSecs > 300

	var totalCost float64
	var inputTokens uint64
	var inputCost float64
	var cacheReadTokens uint64
	var cacheReadCost float64
	var cacheWriteTokens uint64
	var cacheWriteCost float64
	var outputTokens uint64
	var outputCost float64
	var compactionTokens uint64
	var compactionCost float64
	var serverToolTokens uint64
	var serverToolCost float64

	timeline := []any{}
	var lastStopReason *string
	fastModeUsed := false

	var responses, messages []any
	if cp, ok := asObj(t.Checkpoint); ok {
		responses, _ = asArr(cp["responses"])
		messages, _ = asArr(cp["messages"])
	}

	for attIdx, att := range t.Attempts {
		effectiveSpeed := att.RequestedSpeed
		if att.ActualSpeed != nil {
			effectiveSpeed = *att.ActualSpeed
		}
		isFast := effectiveSpeed == "fast" || t.BotFast && !config.APIBotFastRefused(t.Model)
		if isFast {
			fastModeUsed = true
		}
		speedFactor := 1.0
		if isFast {
			speedFactor = 2.0
		}

		var attemptCost float64
		if att.EstimatedMicro != nil {
			attemptCost = float64(*att.EstimatedMicro) / 1_000_000.0
		} else {
			attemptCost = 0
		}
		if att.State == "recorded" {
			totalCost += attemptCost
		}

		var usage map[string]any
		if att.UsageRaw != nil {
			if v, err := serdejsonDecode(*att.UsageRaw); err == nil {
				usage, _ = asObj(v)
			}
		}

		var reqDurationMS *uint64
		if d, ok := asU64(usage["duration_ms"]); ok {
			reqDurationMS = &d
		} else if att.FinishedAt != nil {
			reqDurationMS = parseDeltaMS(*att.FinishedAt, att.CreatedAt)
		}

		var respFallback map[string]any
		if att.Ordinal >= 0 && att.Ordinal < int64(len(responses)) {
			respFallback, _ = asObj(responses[att.Ordinal])
		}
		var respStopReason *string
		if s, ok := asStr(respFallback["stop_reason"]); ok {
			respStopReason = &s
		}

		reqStopReason := respStopReason
		if s, ok := asStr(usage["stop_reason"]); ok {
			reqStopReason = &s
		}

		if reqStopReason != nil {
			lastStopReason = reqStopReason
		}

		iterations, _ := asArr(usage["iterations"])
		if len(iterations) > 0 {
			for _, it := range iterations {
				itObj, _ := asObj(it)
				itType := strOr(itObj["type"], "message")
				itIn := u64Or(itObj["input_tokens"], 0)
				itOut := u64Or(itObj["output_tokens"], 0)
				itRead := u64Or(itObj["cache_read_input_tokens"], 0)
				itWrite := u64Or(itObj["cache_creation_input_tokens"], 0)

				writeRate := r.write5m
				if isTTL1h {
					writeRate = r.write1h
				}
				itCost := (fl(itIn)*r.input + fl(itWrite)*writeRate + fl(itRead)*r.read + fl(itOut)*r.output) * speedFactor / 10_000_000.0

				if itType == "compaction" {
					compactionTokens += itIn + itOut + itRead + itWrite
					compactionCost += itCost
				} else {
					inputTokens += itIn
					inputCost += mulF(fl(itIn)*r.input, speedFactor) / 10_000_000.0
					outputTokens += itOut
					outputCost += mulF(fl(itOut)*r.output, speedFactor) / 10_000_000.0
					cacheReadTokens += itRead
					cacheReadCost += mulF(fl(itRead)*r.read, speedFactor) / 10_000_000.0
					cacheWriteTokens += itWrite
					cacheWriteCost += mulF(fl(itWrite)*writeRate, speedFactor) / 10_000_000.0
				}

				timeline = append(timeline, map[string]any{
					"type":               "request",
					"ordinal":            att.Ordinal,
					"timestamp":          att.CreatedAt,
					"iteration_type":     itType,
					"input_tokens":       itIn,
					"cache_read_tokens":  itRead,
					"cache_write_tokens": itWrite,
					"output_tokens":      itOut,
					"cost_usd":           itCost,
					"stop_reason":        optStr(reqStopReason),
					"duration_ms":        optU64(reqDurationMS),
					"speed":              effectiveSpeed,
				})
			}
		} else {
			uIn := u64Or(usage["input_tokens"], 0)
			uOut := u64Or(usage["output_tokens"], 0)
			uRead := orKey(usage, "cache_read_input_tokens", "cached_tokens")
			uWrite := orKey(usage, "cache_creation_input_tokens", "cache_write_tokens")
			inFactor, outFactor := 1.0, 1.0
			if hasTable {
				long := uIn > table.LongContextOver
				sub := uRead + uWrite
				if sub < uRead {
					sub = ^uint64(0)
				}
				if uIn > sub {
					uIn -= sub
				} else {
					uIn = 0
				}
				if long {
					inFactor, outFactor = 2.0, 1.5
				}
			}
			_, uServerTool := usage["server_tool_use"]

			writeRate := r.write5m
			if isTTL1h {
				writeRate = r.write1h
			}

			cIn := mulF(fl(uIn)*r.input, speedFactor) * inFactor / 10_000_000.0
			cRead := mulF(fl(uRead)*r.read, speedFactor) * inFactor / 10_000_000.0
			cWrite := mulF(fl(uWrite)*writeRate, speedFactor) * inFactor / 10_000_000.0
			cOut := mulF(fl(uOut)*r.output, speedFactor) * outFactor / 10_000_000.0

			inputTokens += uIn
			inputCost += cIn
			cacheReadTokens += uRead
			cacheReadCost += cRead
			cacheWriteTokens += uWrite
			cacheWriteCost += cWrite
			outputTokens += uOut
			outputCost += cOut

			if uServerTool {
				serverToolTokens += 1
				serverToolCost += 0.0
			}

			timeline = append(timeline, map[string]any{
				"type":               "request",
				"ordinal":            att.Ordinal,
				"timestamp":          att.CreatedAt,
				"iteration_type":     "message",
				"input_tokens":       uIn,
				"cache_read_tokens":  uRead,
				"cache_write_tokens": uWrite,
				"output_tokens":      uOut,
				"cost_usd":           attemptCost,
				"stop_reason":        optStr(reqStopReason),
				"duration_ms":        optU64(reqDurationMS),
				"speed":              effectiveSpeed,
			})
		}

		recorded, hasRecorded := asArr(usage["tools"])
		if hasRecorded {
			for _, tv := range recorded {
				tool, _ := asObj(tv)
				name := strOr(tool["name"], "unknown")
				var dur any
				if d, ok := asU64(tool["duration_ms"]); ok {
					dur = d
				}
				isErr, _ := asBool(tool["is_error"])
				timeline = append(timeline, map[string]any{
					"type":        "tool",
					"name":        name,
					"duration_ms": dur,
					"is_error":    isErr,
				})
			}
		} else if respFallback != nil {
			blocks, _ := asArr(respFallback["content"])
			for _, bv := range blocks {
				b, _ := asObj(bv)
				if t, _ := asStr(b["type"]); t == "function_call" {
					callID := strOr(b["call_id"], "")
					isErr := anyMessage(messages, func(m map[string]any) bool {
						if role, _ := asStr(m["role"]); role != "tool_results" {
							return false
						}
						content, _ := asObj(m["content"])
						results, _ := asArr(content["results"])
						return anyObj(results, func(r map[string]any) bool {
							id, ok := asStr(r["call_id"])
							e, eok := asBool(r["is_error"])
							return ok && id == callID && eok && e
						})
					})
					timeline = append(timeline, map[string]any{
						"type":        "tool",
						"name":        strOr(b["name"], "unknown"),
						"duration_ms": nil,
						"is_error":    isErr,
					})
					continue
				}
				if t, _ := asStr(b["type"]); t == "tool_use" {
					toolID := strOr(b["id"], "")
					name := strOr(b["name"], "unknown")
					isErr := anyMessage(messages, func(m map[string]any) bool {
						arr, ok := asArr(m["content"])
						if !ok {
							return false
						}
						return anyObj(arr, func(blk map[string]any) bool {
							typ, _ := asStr(blk["type"])
							id, _ := asStr(blk["tool_use_id"])
							e, eok := asBool(blk["is_error"])
							return typ == "tool_result" && id == toolID && eok && e
						})
					})
					timeline = append(timeline, map[string]any{
						"type":        "tool",
						"name":        name,
						"duration_ms": nil,
						"is_error":    isErr,
					})
				}
			}
		}

		if attIdx == len(t.Attempts)-1 && reqStopReason != nil {
			lastStopReason = reqStopReason
		}
	}

	var haltReason string
	switch {
	case t.StartError != nil:
		haltReason = *t.StartError
	case lastStopReason != nil:
		haltReason = *lastStopReason
	case t.Status == "completed":
		haltReason = "end_turn"
	default:
		haltReason = t.Status
	}

	timeline = append(timeline, map[string]any{
		"type":        "turn_end",
		"timestamp":   optStr(t.CompletedAt),
		"status":      t.Status,
		"halt_reason": haltReason,
	})

	calculatedSum := inputCost + cacheReadCost + cacheWriteCost + outputCost + compactionCost + serverToolCost
	baseCost := calculatedSum
	if totalCost > 0.0 {
		baseCost = totalCost
	}

	pct := func(cost float64) float64 {
		if baseCost > 0.0 {
			return clamp01to100((cost / baseCost) * 100.0)
		}
		return 0.0
	}

	cat := func(tokens uint64, cost float64) map[string]any {
		return map[string]any{"tokens": tokens, "cost_usd": cost, "percentage": pct(cost)}
	}
	breakdown := map[string]any{
		"input":       cat(inputTokens, inputCost),
		"cache_read":  cat(cacheReadTokens, cacheReadCost),
		"cache_write": cat(cacheWriteTokens, cacheWriteCost),
		"output":      cat(outputTokens, outputCost),
		"compaction":  cat(compactionTokens, compactionCost),
		"server_tool": cat(serverToolTokens, serverToolCost),
	}

	type categoryRow struct {
		key, label string
		tokens     uint64
		cost       float64
	}
	categories := []categoryRow{
		{"cache_write", "快取寫入", cacheWriteTokens, cacheWriteCost},
		{"input", "一般輸入", inputTokens, inputCost},
		{"output", "輸出", outputTokens, outputCost},
		{"cache_read", "快取讀取", cacheReadTokens, cacheReadCost},
		{"compaction", "對話壓縮", compactionTokens, compactionCost},
		{"server_tool", "伺服器工具", serverToolTokens, serverToolCost},
	}
	largest := map[string]any{"category": "input", "label": "一般輸入", "cost_usd": 0.0, "percentage": 0.0}
	largestCost := 0.0
	largestPct := 0.0
	for _, c := range categories {
		if c.cost > largestCost || (largestCost == 0.0 && c.tokens > 0) {
			largestPct = pct(c.cost)
			largestCost = c.cost
			largest = map[string]any{"category": c.key, "label": c.label, "cost_usd": c.cost, "percentage": largestPct}
		}
	}
	largestCategory, _ := asStr(largest["category"])

	suggestions := []any{}

	cacheWrite := breakdown["cache_write"].(map[string]any)
	if cacheWriteTokens > 0 && cacheWriteCost > 0.0 {
		sf := 1.0
		if fastModeUsed {
			sf = 2.0
		}
		hitCost := mulF(fl(cacheWriteTokens)*r.read, sf) / 10_000_000.0
		savings := max(cacheWriteCost-hitCost, 0.0)
		if savings >= 0.0005 {
			p := roundHalfAway(savings / cacheWriteCost * 100)
			ttlLabel := "5 分鐘"
			if isTTL1h {
				ttlLabel = "1 小時"
			}
			suggestions = append(suggestions, fmt.Sprintf("快取冷掉重寫花費 $%.3f；若在快取保留期（%s）內送出，快取讀取僅需 $%.3f，可省約 $%.3f（省 %.0f%%）。",
				cacheWrite["cost_usd"].(float64), ttlLabel, hitCost, savings, p))
		}
	}

	if fastModeUsed && baseCost > 0.001 {
		suggestions = append(suggestions, fmt.Sprintf("本回合使用了 fast 模式（2× 費率），若切換為 standard 模式可省下約 $%.3f（省 50%%）。", baseCost*0.5))
	}

	output := breakdown["output"].(map[string]any)
	if largestCategory == "output" && outputCost >= 0.005 && pct(outputCost) >= 40.0 {
		suggestions = append(suggestions, fmt.Sprintf("輸出（含深度思考）佔了本回合 %.1f%% 的花費（$%.3f）。若任務不需要極深層推理，可考慮調低思考強度（thinking effort）以降低輸出 token 費用。", largestPct, output["cost_usd"].(float64)))
	}

	if compactionCost >= 0.001 {
		suggestions = append(suggestions, fmt.Sprintf("對話累積過長觸發了伺服器端壓縮（花費 $%.3f）。建議開新對話或精簡上下文，避免重複壓縮歷史。", compactionCost))
	}

	if len(t.Attempts) >= 4 {
		suggestions = append(suggestions, fmt.Sprintf("本回合進行了 %d 次 API 請求與工具來回。若將多個工具操作合併或批次處理，可大幅減少 API 請求次數與重複上下文傳輸成本。", len(t.Attempts)))
	}

	if len(suggestions) == 0 {
		suggestions = append(suggestions, "本回合花費結構合理，快取與用量配置皆屬良好。")
	}

	summary := map[string]any{
		"total_cost_usd": baseCost,
		"breakdown":      breakdown,
		"largest_item":   largest,
		"suggestions":    suggestions,
	}

	return map[string]any{
		"bot_id":         t.BotID,
		"turn_id":        t.TurnID,
		"status":         t.Status,
		"halt_reason":    haltReason,
		"total_cost_usd": baseCost,
		"duration_ms":    optU64(t.DurationMS),
		"created_at":     t.CreatedAt,
		"completed_at":   optStr(t.CompletedAt),
		"summary":        summary,
		"timeline":       timeline,
	}
}

func clamp01to100(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func roundHalfAway(v float64) float64 {
	if v < 0 {
		return -roundHalfAway(-v)
	}
	return float64(int64(v + 0.5))
}

func orKey(m map[string]any, first, second string) uint64 {
	if has(m, first) {
		return u64Or(m[first], 0)
	}
	return u64Or(m[second], 0)
}

func anyMessage(messages []any, pred func(map[string]any) bool) bool {
	for _, mv := range messages {
		m, ok := asObj(mv)
		if ok && pred(m) {
			return true
		}
	}
	return false
}

func anyObj(items []any, pred func(map[string]any) bool) bool {
	for _, iv := range items {
		m, ok := asObj(iv)
		if ok && pred(m) {
			return true
		}
	}
	return false
}

func serdejsonDecode(raw string) (any, error) {
	return serdejson.DecodeAny(raw)
}
