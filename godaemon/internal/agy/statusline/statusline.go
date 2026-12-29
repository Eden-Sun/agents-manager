package statusline

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type object = map[string]any

func decodeJSON(raw string) any {
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		return nil
	}
	return v
}

func encodeJSON(v any) (string, bool) {
	s, err := serdejson.MarshalSortedString(v)
	return s, err == nil
}

func first(m object, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v
		}
	}
	return nil
}

func at(v any, path ...string) any {
	for _, k := range path {
		m, ok := v.(object)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func asObject(v any) object {
	m, _ := v.(object)
	return m
}

func asInt(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	return i, err == nil
}

func asUint(v any) (uint64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(n.String(), 10, 64)
	return u, err == nil
}

func asPercent(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	p, err := n.Float64()
	if err != nil || math.IsInf(p, 0) || math.IsNaN(p) || p < 0 {
		return 0, false
	}
	return math.Min(math.Round(p*10)/10, 100), true
}

func trimmed(v any) (string, bool) {
	s, ok := v.(string)
	s = strings.TrimSpace(s)
	return s, ok && s != ""
}

func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

func usedPercentage(tokens int64, size uint64) float64 {
	raw := float64(max(tokens, 0)) / float64(size) * 100
	return math.Min(math.Round(raw*10)/10, 100)
}

func StatusJSON(model *string, contextTokens *int64, window uint64) (string, bool) {
	if model == nil && contextTokens == nil {
		return "", false
	}
	v := object{}
	if model != nil {
		v["model"] = object{"id": *model, "display_name": *model}
	}
	if contextTokens != nil {
		size := max(window, 1)
		v["context_window"] = object{
			"total_input_tokens":  *contextTokens,
			"context_window_size": size,
			"used_percentage":     usedPercentage(*contextTokens, size),
		}
	}
	return encodeJSON(v)
}

func HasStatusline(statusJSON *string) bool {
	if statusJSON == nil {
		return false
	}
	v := decodeJSON(*statusJSON)
	if b, ok := at(v, "_agm_statusline").(bool); ok && b {
		return true
	}
	_, ok := at(v, "agent_state").(string)
	return ok
}

func rawEffort(payload object) (string, bool) {
	for _, v := range []any{at(payload, "model", "effort"), at(payload, "effort", "level"), payload["effort"]} {
		if s, ok := v.(string); ok {
			return strings.TrimSpace(s), true
		}
	}
	return "", false
}

func isASCIIAlnum(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func ModelSlugFromStatusline(payload any) (string, bool) {
	root := asObject(payload)
	id, ok := trimmed(at(root, "model", "id"))
	if !ok {
		return "", false
	}
	lower := lowerASCII(id)
	if runaux.AgyIsOrchestrator(lower) {
		return lower, true
	}
	if slug, ok := runaux.AgyDisplayNameToSlug(id); ok {
		return slug, true
	}
	if effort, ok := rawEffort(root); ok && effort != "" && isASCIIAlnum(effort) {
		effort = lowerASCII(effort)
		if !strings.HasSuffix(lower, "-"+effort) {
			if combined := lower + "-" + effort; runaux.AgyModelAllowed(combined) {
				return combined, true
			}
		}
	}
	if runaux.AgyModelAllowed(lower) {
		return lower, true
	}
	return "", false
}

func HasWaitingSubagent(v any) bool {
	list, ok := v.([]any)
	if !ok {
		return false
	}
	for _, item := range list {
		if s, ok := trimmed(first(asObject(item), "status")); ok && lowerASCII(s) == "waiting" {
			return true
		}
	}
	return false
}

func StatusJSONFromStatusline(payload any, prevStatusJSON, fallbackModel *string, fallbackWindow uint64) (string, bool) {
	obj, ok := payload.(object)
	if !ok {
		return "", false
	}
	var prev any
	if prevStatusJSON != nil {
		prev = decodeJSON(*prevStatusJSON)
	}
	out := object{"_agm_statusline": true}
	statuslineModel(out, obj, prev, fallbackModel)
	if cw := asObject(first(obj, "context_window", "contextWindow")); cw != nil {
		if c, ok := contextReading(cw, prev, fallbackWindow); ok {
			out["context_window"] = c
		} else {
			keepContext(out, prev)
		}
	} else {
		keepContext(out, prev)
	}
	if state, ok := trimmed(first(obj, "agent_state", "agentState")); ok {
		out["agent_state"] = state
	}
	subagents := first(obj, "subagents")
	out["tool_confirmation_pending"] = ConfirmationPending(obj)
	if list, ok := subagents.([]any); ok {
		out["subagents"] = list
	}
	tasks, _ := asUint(first(obj, "task_count", "taskCount"))
	out["task_count"] = uint32(tasks)
	pending, _ := asUint(first(obj, "pending_input_count", "pendingInputCount"))
	out["pending_input_count"] = uint32(pending)
	if q := obj["quota"]; q != nil {
		out["quota"] = q
	} else if q := at(prev, "quota"); q != nil {
		out["quota"] = q
	}
	return encodeJSON(out)
}

func ConfirmationPending(payload any) bool {
	obj := asObject(payload)
	if confirm, _ := first(obj, "tool_confirmation_pending", "toolConfirmationPending").(bool); confirm {
		return true
	}
	subagents, _ := obj["subagents"].([]any)
	for _, sub := range subagents {
		if status, ok := trimmed(asObject(sub)["status"]); ok && lowerASCII(status) == "waiting" {
			return true
		}
	}
	return false
}

func statuslineModel(out, obj object, prev any, fallbackModel *string) {
	rawModel := asObject(obj["model"])
	slug, haveSlug := ModelSlugFromStatusline(obj)
	if !haveSlug {
		slug, haveSlug = trimmed(rawModel["id"])
	}
	if !haveSlug {
		slug, haveSlug = at(prev, "model", "id").(string)
	}
	if !haveSlug && fallbackModel != nil {
		slug, haveSlug = *fallbackModel, true
	}
	display, haveDisplay := trimmed(first(rawModel, "display_name", "displayName"))
	if !haveDisplay {
		display, haveDisplay = at(prev, "model", "display_name").(string)
	}
	if !haveDisplay {
		display = slug
	}
	effort, haveEffort := rawEffort(obj)
	effort = lowerASCII(effort)
	haveEffort = haveEffort && effort != ""
	if !haveEffort {
		effort, haveEffort = at(prev, "model", "effort").(string)
	}
	if !haveEffort {
		effort, haveEffort = at(prev, "effort", "level").(string)
	}
	if haveSlug {
		m := object{"id": slug, "display_name": display}
		if haveEffort {
			m["effort"] = effort
		}
		if bucket, haveBucket := trimmed(rawModel["quota_bucket"]); haveBucket {
			m["quota_bucket"] = bucket
		}
		out["model"] = m
	}
	if haveEffort {
		out["effort"] = object{"level": effort}
	}
}

func keepContext(out object, prev any) {
	if cw := asObject(at(prev, "context_window")); cw != nil {
		out["context_window"] = cw
	}
}

func tokenField(m object, keys ...string) (int64, bool) {
	n, ok := asInt(first(m, keys...))
	return n, ok && n >= 0
}

func contextReading(cw object, prev any, fallbackWindow uint64) (object, bool) {
	rawSize, _ := asUint(first(cw, "context_window_size", "contextWindowSize"))
	size := rawSize
	if size == 0 {
		size, _ = asUint(at(prev, "context_window", "context_window_size"))
	}
	if size == 0 {
		size = max(fallbackWindow, 1)
	}
	var usage object
	var tokens int64
	haveTokens := false
	if u := asObject(first(cw, "current_usage", "currentUsage")); u != nil {
		either := func(a, b []string) int64 {
			if n, ok := tokenField(u, a...); ok {
				return n
			}
			n, _ := tokenField(u, b...)
			return n
		}
		input, _ := tokenField(u, "input_tokens", "inputTokens")
		output, _ := tokenField(u, "output_tokens", "outputTokens")
		creation := either([]string{"cache_creation_input_tokens", "cacheCreationInputTokens"}, []string{"cache_creation_tokens", "cacheCreationTokens"})
		read := either([]string{"cache_read_input_tokens", "cacheReadInputTokens"}, []string{"cache_read_tokens", "cacheReadTokens"})
		usage = object{
			"input_tokens":                input,
			"output_tokens":               output,
			"cache_creation_input_tokens": creation,
			"cache_read_input_tokens":     read,
		}
		if sum := input + creation + read; sum > 0 {
			tokens, haveTokens = sum, true
		}
	}
	if !haveTokens {
		tokens, haveTokens = tokenField(cw, "total_input_tokens", "totalInputTokens")
	}
	pct, havePct := asPercent(first(cw, "used_percentage", "usedPercentage"))
	if !(haveTokens && tokens > 0 || havePct && pct > 0 || rawSize > 0) {
		return nil, false
	}
	if !haveTokens {
		tokens = 0
	}
	if !(havePct && (pct > 0 || tokens == 0)) {
		pct = usedPercentage(tokens, size)
	}
	c := object{"total_input_tokens": tokens, "context_window_size": size, "used_percentage": pct}
	if total, ok := asInt(first(cw, "total_output_tokens", "totalOutputTokens")); ok {
		c["total_output_tokens"] = total
	}
	if rem, ok := asPercent(first(cw, "remaining_percentage", "remainingPercentage")); ok {
		c["remaining_percentage"] = rem
	}
	if usage != nil {
		c["current_usage"] = usage
	}
	return c, true
}

func tokenCount(text string) (int64, bool) {
	end := strings.IndexFunc(text, func(r rune) bool { return !(r >= '0' && r <= '9' || r == '.') })
	if end < 0 {
		return 0, false
	}
	value, err := strconv.ParseFloat(text[:end], 64)
	if err != nil {
		return 0, false
	}
	var scale float64
	switch text[end] {
	case 'k', 'K':
		scale = 1_000
	case 'M':
		scale = 1_000_000
	default:
		return 0, false
	}
	n := math.Round(value * scale)
	if math.IsInf(n, 0) || n < 0 {
		return 0, false
	}
	return int64(n), true
}

func ParseCompactionLine(screen string) (before, after int64, ok bool) {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		if !strings.Contains(line, "→ ~") || !strings.Contains(line, "context ") {
			continue
		}
		arrow := strings.LastIndex(line, "→ ~")
		head := line[:arrow]
		ctx := strings.LastIndex(head, "context ")
		if ctx < 0 {
			return 0, 0, false
		}
		before, okBefore := tokenCount(head[ctx+len("context "):])
		after, okAfter := tokenCount(line[arrow+len("→ ~"):])
		if !okBefore || !okAfter || before <= 0 {
			return 0, 0, false
		}
		return before, after, true
	}
	return 0, 0, false
}

func CompactedStatusJSON(statusJSON *string, after int64, sizeFallback uint64) (string, bool) {
	if statusJSON == nil {
		return "", false
	}
	v := asObject(decodeJSON(*statusJSON))
	cw := asObject(v["context_window"])
	if cw == nil {
		return "", false
	}
	size, _ := asUint(cw["context_window_size"])
	if size == 0 {
		size = max(sizeFallback, 1)
	}
	if ceiling, ok := percentBase(cw); ok && ceiling*100 < size*99 {
		size = ceiling
	}
	cw["total_input_tokens"] = after
	cw["used_percentage"] = usedPercentage(after, size)
	return encodeJSON(v)
}

func percentBase(cw object) (uint64, bool) {
	tokens, ok := asInt(cw["total_input_tokens"])
	if !ok || tokens <= 0 {
		return 0, false
	}
	pct, ok := asPercent(cw["used_percentage"])
	if !ok || pct <= 0 || pct >= 100 {
		return 0, false
	}
	base := math.Round(float64(tokens) * 100 / pct)
	if base < 1 || base >= math.MaxInt64 {
		return 0, false
	}
	return uint64(base), true
}

func StaleHeldContext(rich string, prev *string, preCompact int64) (string, bool) {
	incoming := asObject(decodeJSON(rich))
	total, ok := asInt(at(incoming, "context_window", "total_input_tokens"))
	if !ok || total < preCompact || prev == nil {
		return "", false
	}
	cw, ok := asObject(decodeJSON(*prev))["context_window"]
	if !ok {
		return "", false
	}
	incoming["context_window"] = cw
	return encodeJSON(incoming)
}

type Compactions struct {
	mu      sync.Mutex
	before  map[string]int64
	applied map[string]string
}

func NewCompactions() *Compactions {
	return &Compactions{before: map[string]int64{}, applied: map[string]string{}}
}

func (c *Compactions) PreCompactTokens(runID string) (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.before[runID]
	return n, ok
}

func (c *Compactions) ForgetPreCompact(runID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.before, runID)
}

func (c *Compactions) Unapply(runID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.applied, runID)
	delete(c.before, runID)
}

func (c *Compactions) RetainRuns(active []string) {
	if c == nil {
		return
	}
	keep := make(map[string]struct{}, len(active))
	for _, id := range active {
		keep[id] = struct{}{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.before {
		if _, ok := keep[id]; !ok {
			delete(c.before, id)
		}
	}
	for id := range c.applied {
		if _, ok := keep[id]; !ok {
			delete(c.applied, id)
		}
	}
}

func (c *Compactions) Update(runID string, statusJSON *string, screen string, sizeFallback uint64) (string, bool) {
	before, after, ok := ParseCompactionLine(screen)
	if !ok {
		return "", false
	}
	key := strconv.FormatInt(before, 10) + ">" + strconv.FormatInt(after, 10)
	c.mu.Lock()
	seen := c.applied[runID] == key
	c.mu.Unlock()
	if seen {
		return "", false
	}
	updated, ok := CompactedStatusJSON(statusJSON, after, sizeFallback)
	if !ok {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.applied[runID] == key {
		return "", false
	}
	c.applied[runID] = key
	c.before[runID] = before
	return updated, true
}
