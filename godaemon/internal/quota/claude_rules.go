package quota

import (
	"maps"
	"strings"
	"sync"
)

type claudeRulesT struct {
	noFiveHour map[string]bool
	planLabel  map[string]string
	ultraKeys  map[string]bool
}

var (
	claudeRulesMu sync.RWMutex
	claudeRulesV  = claudeRulesT{noFiveHour: map[string]bool{}, planLabel: map[string]string{}, ultraKeys: map[string]bool{}}
)

func SetClaudeQuotaRules(noFiveHour []string, planLabel map[string]string) bool {
	next := map[string]bool{}
	for _, s := range noFiveHour {
		if s = strings.TrimSpace(s); s != "" {
			next[s] = true
		}
	}
	labels := map[string]string{}
	for k, v := range planLabel {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k != "" && v != "" {
			labels[k] = v
		}
	}
	claudeRulesMu.Lock()
	defer claudeRulesMu.Unlock()
	if maps.Equal(claudeRulesV.noFiveHour, next) && maps.Equal(claudeRulesV.planLabel, labels) {
		return false
	}
	claudeRulesV.noFiveHour = next
	claudeRulesV.planLabel = labels
	return true
}

func ClaudeIdentityOfKey(key string) (string, bool) {
	base := key
	if i := strings.LastIndex(key, "/"); i >= 0 {
		base = key[i+1:]
	}
	if base == "claude" {
		return "cc0", true
	}
	if id, ok := strings.CutPrefix(base, "claude:"); ok && id != "" {
		return id, true
	}
	return "", false
}

func ClaudePlanOverride(key string) (string, bool) {
	id, ok := ClaudeIdentityOfKey(key)
	if !ok {
		return "", false
	}
	claudeRulesMu.RLock()
	defer claudeRulesMu.RUnlock()
	l, ok := claudeRulesV.planLabel[id]
	return l, ok
}

func planIsUltra(plan string) bool {
	return strings.Contains(strings.ToLower(plan), "ultra")
}

func noteClaudePlan(key string, plan *string) {
	if plan == nil {
		return
	}
	claudeRulesMu.Lock()
	defer claudeRulesMu.Unlock()
	if planIsUltra(*plan) {
		claudeRulesV.ultraKeys[key] = true
	} else {
		delete(claudeRulesV.ultraKeys, key)
	}
}

func ClaudeNoFiveHour(key string) bool {
	id, ok := ClaudeIdentityOfKey(key)
	if !ok {
		return false
	}
	claudeRulesMu.RLock()
	defer claudeRulesMu.RUnlock()
	if claudeRulesV.noFiveHour[id] {
		return true
	}
	if l, ok := claudeRulesV.planLabel[id]; ok {
		return planIsUltra(l)
	}
	return claudeRulesV.ultraKeys[key]
}

func ClaudeIgnoresHit(key string, hit *LimitHit) bool {
	return hit != nil && hit.Bucket != nil && *hit.Bucket == "five_hour" && ClaudeNoFiveHour(key)
}

func StripNoFiveHour(key string, q *Quota) bool {
	if !ClaudeNoFiveHour(key) {
		return false
	}
	changed := q.FiveHour != nil
	q.FiveHour = nil
	if ClaudeIgnoresHit(key, q.LimitHit) {
		q.LimitHit = nil
		changed = true
	}
	return changed
}

func ApplyClaudeQuotaRules(key string, q *Quota) bool {
	if _, ok := ClaudeIdentityOfKey(key); !ok {
		return false
	}
	changed := false
	if label, ok := ClaudePlanOverride(key); ok {
		if q.Plan == nil || *q.Plan != label {
			l := label
			q.Plan = &l
			changed = true
		}
	}
	noteClaudePlan(key, q.Plan)
	return StripNoFiveHour(key, q) || changed
}
