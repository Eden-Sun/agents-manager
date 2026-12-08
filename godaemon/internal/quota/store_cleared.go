package quota

import "time"

func (s *Store) LimitClearedSince(keys []string, since time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		if t, ok := s.clearedAt[s.clearedKey(k)]; ok && t.After(since) {
			return true
		}
	}
	return false
}
