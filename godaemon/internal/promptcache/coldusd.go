package promptcache

import "math"

type Pricer func(model string) (inputPerMTok, readMultiplier float64, ok bool)

func (s *Store) SetPricer(p Pricer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pricer = p
}

func (s *Store) coldUSD(statusJSON string) (cold, warm float64, ok bool) {
	s.mu.Lock()
	pricer := s.pricer
	s.mu.Unlock()
	v, ok := decodeObject(statusJSON)
	if !ok || pricer == nil {
		return 0, 0, false
	}
	model, _ := strOf(v, "model", "id")
	input, readMultiplier, priced := pricer(model)
	tokens, _ := i64Of(v, "prompt_cache", "recache_tokens_if_cold")
	pc, _ := v["prompt_cache"].(map[string]any)
	ttl := ttlSecsOf(pc["ttl"])
	if !priced || tokens <= 0 || ttl == nil {
		return 0, 0, false
	}
	var write float64
	switch *ttl {
	case 300:
		write = 1.25
	case 3600:
		write = 2
	default:
		return 0, 0, false
	}
	base := float64(tokens) / 1e6 * input
	round := func(n float64) float64 { return math.Round(n*1e4) / 1e4 }
	return round(base * write), round(base * readMultiplier), true
}
