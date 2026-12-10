package quota

import (
	"maps"
	"sort"
	"strings"
	"sync"
)

type claudeRules struct {
	mu         sync.RWMutex
	noFiveHour map[string]struct{}
	planLabel  map[string]string
	ultraKeys  map[string]struct{}
}

func ClaudeIdentityOfKey(key string) (string, bool) {
	base := key
	if i := strings.LastIndexByte(key, '/'); i >= 0 {
		base = key[i+1:]
	}
	if base == "claude" {
		return "cc0", true
	}
	id, ok := strings.CutPrefix(base, "claude:")
	if !ok || id == "" {
		return "", false
	}
	return id, true
}

func planIsUltra(plan string) bool {
	return strings.Contains(strings.ToLower(plan), "ultra")
}

func (s *Store) SetClaudeQuotaRules(noFiveHour []string, planLabel map[string]string) bool {
	next := map[string]struct{}{}
	for _, id := range noFiveHour {
		if id = strings.TrimSpace(id); id != "" {
			next[id] = struct{}{}
		}
	}
	labels := map[string]string{}
	for k, v := range planLabel {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k != "" && v != "" {
			labels[k] = v
		}
	}
	r := &s.rules
	r.mu.Lock()
	defer r.mu.Unlock()
	if maps.Equal(r.noFiveHour, next) && maps.Equal(r.planLabel, labels) {
		return false
	}
	r.noFiveHour = next
	r.planLabel = labels
	return true
}

func (s *Store) ClaudePlanOverride(key string) (string, bool) {
	id, ok := ClaudeIdentityOfKey(key)
	if !ok {
		return "", false
	}
	s.rules.mu.RLock()
	defer s.rules.mu.RUnlock()
	label, ok := s.rules.planLabel[id]
	return label, ok
}

func (s *Store) noteClaudePlan(key string, plan *string) {
	if plan == nil {
		return
	}
	r := &s.rules
	r.mu.Lock()
	defer r.mu.Unlock()
	if planIsUltra(*plan) {
		if r.ultraKeys == nil {
			r.ultraKeys = map[string]struct{}{}
		}
		r.ultraKeys[key] = struct{}{}
		return
	}
	delete(r.ultraKeys, key)
}

func (s *Store) NoFiveHour(key string) bool {
	id, ok := ClaudeIdentityOfKey(key)
	if !ok {
		return false
	}
	r := &s.rules
	r.mu.RLock()
	defer r.mu.RUnlock()
	if _, ok := r.noFiveHour[id]; ok {
		return true
	}
	if label, ok := r.planLabel[id]; ok {
		return planIsUltra(label)
	}
	_, ultra := r.ultraKeys[key]
	return ultra
}

func (s *Store) IgnoresHit(key string, hit *LimitHit) bool {
	return hit != nil && hit.Bucket != nil && *hit.Bucket == "five_hour" && s.NoFiveHour(key)
}

func (s *Store) stripNoFiveHour(key string, q *Quota) bool {
	if !s.NoFiveHour(key) {
		return false
	}
	changed := q.FiveHour != nil
	q.FiveHour = nil
	if q.LimitHit != nil && s.IgnoresHit(key, q.LimitHit) {
		q.LimitHit = nil
		changed = true
	}
	return changed
}

func (s *Store) applyClaudeQuotaRules(key string, q *Quota) bool {
	if _, ok := ClaudeIdentityOfKey(key); !ok {
		return false
	}
	changed := false
	if label, ok := s.ClaudePlanOverride(key); ok && (q.Plan == nil || *q.Plan != label) {
		q.Plan = strp(label)
		changed = true
	}
	s.noteClaudePlan(key, q.Plan)
	return s.stripNoFiveHour(key, q) || changed
}

func (s *Store) SweepNoFiveHour() []string {
	s.mu.Lock()
	var keys []string
	for k := range s.quotas {
		if _, ok := ClaudeIdentityOfKey(k); ok {
			keys = append(keys, k)
		}
	}
	s.mu.Unlock()
	sort.Strings(keys)
	var swept []string
	for _, key := range keys {
		release := s.writes.Lock(key)
		s.mu.Lock()
		q, ok := s.quotas[key]
		if !ok {
			s.mu.Unlock()
			release()
			continue
		}
		q = q.Clone()
		if !s.applyClaudeQuotaRules(key, &q) {
			s.mu.Unlock()
			release()
			continue
		}
		s.quotas[key] = q.Clone()
		_, stale := s.stale[key]
		s.mu.Unlock()
		s.persist(key, q)
		release()
		s.emitQuota(q.Host, key, q, stale)
		swept = append(swept, key)
	}
	return swept
}

func (s *Store) KeysWithSource(source string) map[string]struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]struct{}{}
	for k, q := range s.quotas {
		if q.Source == source {
			out[k] = struct{}{}
		}
	}
	return out
}
