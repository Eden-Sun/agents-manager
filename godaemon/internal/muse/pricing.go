package muse

const (
	PriceInputMicrousdPerMillion     = 70_000
	PriceCacheReadMicrousdPerMillion = 2_000
	PriceOutputMicrousdPerMillion    = 350_000
	microusdPerMillionTokensDivisor  = 1_000_000
)

type TokenUsage struct {
	Input         int64
	CacheCreation int64
	CacheRead     int64
	Output        int64
}

func (u TokenUsage) CostMicrousd() int64 {
	return ((u.Input+u.CacheCreation)*PriceInputMicrousdPerMillion +
		u.CacheRead*PriceCacheReadMicrousdPerMillion +
		u.Output*PriceOutputMicrousdPerMillion) / microusdPerMillionTokensDivisor
}

func (u TokenUsage) Add(o TokenUsage) TokenUsage {
	return TokenUsage{
		Input:         u.Input + o.Input,
		CacheCreation: u.CacheCreation + o.CacheCreation,
		CacheRead:     u.CacheRead + o.CacheRead,
		Output:        u.Output + o.Output,
	}
}
