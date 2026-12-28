package keepwarm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	KeepWarmAfterSecs          = int64(58 * 60)
	HotCompactMinTokens        = float64(200_000)
	ClaudeWarmCompactMinTokens = float64(324_000)
	FrozenCompactLeadSecs      = int64(6 * 60)
	KeepWarmText               = "any updates"
	WarmCompactEchoSecs        = int64(10 * 60)
	warmCompactTTLMarginSecs   = int64(2 * 60)
	agyCtxAnchorPrefix         = "agy-ctx:"
	claudeAutoCompactBuffer    = float64(33_000)
	claudeDefaultAutoWindow    = float64(400_000)
)

func ClaudeAutoCompactLimit(statusJSON *string) (float64, bool) {
	status, ok := measuredStatus(statusJSON)
	if !ok || promptcache.ClaudePctIsLegacy(status) {
		return 0, false
	}
	used, ok := ClaudeContextTokens(status)
	if !ok || used <= 0 {
		return 0, false
	}
	cw, _ := status["context_window"].(map[string]any)
	pct, ok := number(cw["used_percentage"])
	if !ok || pct <= 0 || pct > 100 {
		return 0, false
	}
	return math.Round(used / (pct / 100)), true
}

func ClaudeWarmCompactThreshold(limit float64) float64 {
	if limit <= claudeAutoCompactBuffer || limit == claudeDefaultAutoWindow {
		return ClaudeWarmCompactMinTokens
	}
	return math.Round((limit - claudeAutoCompactBuffer) * ClaudeWarmCompactMinTokens / (claudeDefaultAutoWindow - claudeAutoCompactBuffer))
}

func WarmCompactMinTokens(kind string, statusJSON *string, contextTokens *uint32) float64 {
	if kinds.Harness(kind) != "claude" {
		return HotCompactMinTokens
	}
	if contextTokens != nil && *contextTokens > 0 {
		return ClaudeWarmCompactThreshold(float64(*contextTokens))
	}
	if limit, ok := ClaudeAutoCompactLimit(statusJSON); ok && limit > 0 {
		return ClaudeWarmCompactThreshold(limit)
	}
	return ClaudeWarmCompactMinTokens
}

type Step int

const (
	StepWait Step = iota
	StepKeepWarm
	StepWarmCompact
)

type CompactRule struct {
	AnchoredAfterSecs *int64
}

type PlanInputs struct {
	AgeSecs              int64
	CacheAgeSecs         int64
	KeptAgeSecs          *int64
	TTLSecs              int64
	CompactedSinceAnchor bool
	ContextOver          bool
	KeepWarmAfterSecs    int64
}

func DecideStep(i PlanInputs, rule CompactRule) Step {
	cacheHot := i.CacheAgeSecs <= i.TTLSecs-warmCompactTTLMarginSecs
	keep := i.KeptAgeSecs == nil && i.AgeSecs >= i.KeepWarmAfterSecs && i.AgeSecs < i.TTLSecs && i.CacheAgeSecs < i.TTLSecs
	if after := rule.AnchoredAfterSecs; after != nil && i.AgeSecs >= *after {
		if !i.CompactedSinceAnchor && cacheHot && i.ContextOver {
			return StepWarmCompact
		}
		return StepWait
	}
	if rule.AnchoredAfterSecs == nil {
		due := min(i.KeepWarmAfterSecs, i.TTLSecs-warmCompactTTLMarginSecs)
		inWindow := i.KeptAgeSecs != nil && *i.KeptAgeSecs >= due-warmCompactTTLMarginSecs && *i.KeptAgeSecs <= due
		if inWindow && cacheHot && !i.CompactedSinceAnchor && i.ContextOver {
			return StepWarmCompact
		}
	}
	if keep {
		return StepKeepWarm
	}
	return StepWait
}

func DecideFrozen(cacheAgeSecs, ttlSecs int64, compactedSinceAnchor, contextOver bool) Step {
	if ttlSecs >= 2*FrozenCompactLeadSecs && !compactedSinceAnchor && contextOver &&
		cacheAgeSecs >= ttlSecs-FrozenCompactLeadSecs && cacheAgeSecs < ttlSecs-warmCompactTTLMarginSecs {
		return StepWarmCompact
	}
	return StepWait
}

func keepWarmKind(kind string) bool {
	return kinds.Harness(kind) == "claude" || kind == "agy" || kind == "codex"
}

func idleCompactOnly(bot db.Bot) bool { return bot.Kind == "codex" && bot.IsPrimary == 0 }

func Eligible(kind string, isPrimary bool, runState, agentStatus string, inFlight, queued bool) bool {
	return isPrimary && keepWarmKind(kind) && runState == "running" && agentStatus == "idle" && !inFlight && !queued
}

func KeepWarmCrid(anchor string) string { return db.KeepWarmCridPrefix + anchor }

func IsWarmCompactEcho(anchor time.Time, lastCompact *time.Time) bool {
	return lastCompact != nil && !anchor.Before(lastCompact.Add(-5*time.Second)) &&
		!anchor.After(lastCompact.Add(time.Duration(WarmCompactEchoSecs)*time.Second))
}

func WarmCompactNote(ageMin int64) string {
	return fmt.Sprintf("%scache 年齡已 %d 分鐘，自動送出 /compact（熱壓）", db.WarmCompactNotePrefix, ageMin)
}

func IdleCompactNote(ageMin int64) string {
	return fmt.Sprintf("%s已閒置 %d 分鐘，cache 過期前自動送出 /compact", db.IdleCompactNotePrefix, ageMin)
}

func noteFor(bot db.Bot, ageMin int64) string {
	if idleCompactOnly(bot) {
		return IdleCompactNote(ageMin)
	}
	return WarmCompactNote(ageMin)
}

func WarmCompactNoteID(botID, anchor string) string {
	return fmt.Sprintf("warm-compact:%s:%s", botID, anchor)
}

func decodeStatus(statusJSON *string) (map[string]any, bool) {
	if statusJSON == nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(*statusJSON)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	m, _ := v.(map[string]any)
	return m, true
}

func measuredStatus(statusJSON *string) (map[string]any, bool) {
	status, ok := decodeStatus(statusJSON)
	if !ok {
		return nil, false
	}
	for _, marker := range []string{"_agm_resumed_context", "_agm_context_invalidated"} {
		if _, has := status[marker]; has {
			return nil, false
		}
	}
	return status, true
}

func number(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := serdejson.ParseFloat(n.String())
	return f, err == nil
}

func currentUsageSum(cw map[string]any) float64 {
	usage, _ := cw["current_usage"].(map[string]any)
	sum := 0.0
	for _, k := range []string{"input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		if n, ok := number(usage[k]); ok {
			sum += n
		}
	}
	return sum
}

func ClaudeContextPct(status map[string]any, legacy bool) (float64, bool) {
	cwRaw, has := status["context_window"]
	if !has {
		return 0, false
	}
	cw, _ := cwRaw.(map[string]any)
	fallback := func() (float64, bool) {
		if !legacy {
			return 0, false
		}
		return number(cw["used_percentage"])
	}
	size, sizeOK := number(cw["context_window_size"])
	total, totalOK := number(cw["total_input_tokens"])
	if !sizeOK || size <= 0 || !totalOK {
		return fallback()
	}
	inRange := func(p float64) bool { return p >= 0 && p <= 100 }
	if p := total * 100 / size; inRange(p) {
		return p, true
	}
	sum := currentUsageSum(cw)
	if sum <= 0 {
		return fallback()
	}
	if p := sum * 100 / size; inRange(p) {
		return p, true
	}
	return fallback()
}

func ClaudeContextTokens(status map[string]any) (float64, bool) {
	cw, _ := status["context_window"].(map[string]any)
	size, ok := number(cw["context_window_size"])
	if !ok || size <= 0 {
		return 0, false
	}
	inWindow := func(t float64) bool { return t >= 0 && t <= size }
	total, ok := number(cw["total_input_tokens"])
	if !ok {
		return 0, false
	}
	if inWindow(total) {
		return total, true
	}
	if sum := currentUsageSum(cw); sum > 0 && inWindow(sum) {
		return sum, true
	}
	return 0, false
}

func ContextUsedTokensHot(kind string, statusJSON *string) (float64, bool) {
	if kinds.Harness(kind) != "claude" && kind != "agy" {
		return 0, false
	}
	status, ok := measuredStatus(statusJSON)
	if !ok {
		return 0, false
	}
	return ClaudeContextTokens(status)
}

func contextTokens(pc *promptcache.Store, kind, runID string, statusJSON *string) (float64, bool) {
	if kind == "codex" {
		n, ok := pc.CodexContextTokens(runID)
		return float64(n), ok
	}
	return ContextUsedTokensHot(kind, statusJSON)
}

func contextUsedPct(pc *promptcache.Store, kind, runID string, statusJSON *string) *float64 {
	var p float64
	var ok bool
	switch kinds.Harness(kind) {
	case "claude":
		status, measured := measuredStatus(statusJSON)
		if !measured {
			return nil
		}
		p, ok = ClaudeContextPct(status, promptcache.ClaudePctIsLegacy(status))
	case "agy":
		status, measured := measuredStatus(statusJSON)
		if !measured {
			return nil
		}
		cw, _ := status["context_window"].(map[string]any)
		p, ok = number(cw["used_percentage"])
		ok = ok && !math.IsInf(p, 0) && !math.IsNaN(p) && p >= 0
	case "codex":
		p, ok = pc.CodexContextPct(runID)
	}
	if !ok {
		return nil
	}
	return &p
}

func ContextUsedTokens(statusJSON *string) (uint32, bool) {
	status, ok := decodeStatus(statusJSON)
	if !ok {
		return 0, false
	}
	cw, _ := status["context_window"].(map[string]any)
	n, ok := cw["total_input_tokens"].(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	if err != nil || i <= 0 || i > math.MaxUint32 {
		return 0, false
	}
	return uint32(i), true
}
