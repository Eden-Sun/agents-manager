package quota

import "sort"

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
		if !ok || !ApplyClaudeQuotaRules(key, &q) {
			s.mu.Unlock()
			release()
			continue
		}
		s.quotas[key] = q
		_, stale := s.stale[key]
		s.mu.Unlock()
		s.persist(key, q)
		release()
		s.emitQuota(q.Host, key, q, stale)
		swept = append(swept, key)
	}
	return swept
}
