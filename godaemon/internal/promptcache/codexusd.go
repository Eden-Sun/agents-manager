package promptcache

import "math"

func (s *Store) codexColdUSD(runID string, tokens int64) (cold, warm float64, ok bool) {
	s.mu.Lock()
	pricer := s.pricer
	s.mu.Unlock()
	model := s.CodexModel(runID)
	if pricer == nil || model == "" || tokens <= 0 {
		return 0, 0, false
	}
	input, readMultiplier, priced := pricer(model)
	if !priced {
		return 0, 0, false
	}
	base := float64(tokens) / 1e6 * input
	round := func(n float64) float64 { return math.Round(n*1e4) / 1e4 }
	return round(base), round(base * readMultiplier), true
}
