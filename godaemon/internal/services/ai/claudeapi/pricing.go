package claudeapi

import (
	"math"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
)

func PricePerMTok(model string) (input, output float64, ok bool) {
	m := strings.TrimSpace(model)
	switch {
	case strings.HasPrefix(m, "claude-haiku-5-5"):
		return 0.10, 0.50, true
	case strings.HasPrefix(m, "claude-sonnet-5"):
		return 2.0, 10.0, true
	case strings.HasPrefix(m, "claude-opus-5-5"):
		return 4.0, 20.0, true
	case strings.HasPrefix(m, "claude-fable-5-2"):
		return 8.0, 40.0, true
	case strings.HasPrefix(m, "claude-fable-5"):
		return 10.0, 50.0, true
	}
	return 0, 0, false
}

func CacheReadMultiplier(model string) float64 {
	m := strings.TrimSpace(model)
	switch {
	case strings.HasPrefix(m, "claude-fable-5-1"), strings.HasPrefix(m, "claude-fable-5-2"):
		return 0.025
	case strings.HasPrefix(m, "claude-opus-5-5"), strings.HasPrefix(m, "claude-sonnet-5-5"):
		return 0.05
	}
	return 0.1
}

func openAICost(model string, u Usage) (int64, bool) {
	var n [4]uint64
	for i, v := range []*int64{u.InputTokens, u.CacheCreationInputTokens, u.CacheReadInputTokens, u.OutputTokens} {
		if v == nil {
			continue
		}
		if *v < 0 {
			return 0, false
		}
		n[i] = uint64(*v)
	}
	input, write, read, output := n[0], n[1], n[2], n[3]
	if input+write < input || input+write+read < read {
		return 0, false
	}
	cost, err := openai.Settle(strings.TrimSpace(model), openai.Usage{InputTokens: input + write + read, CachedTokens: read, CacheWriteTokens: write, OutputTokens: output}, nil)
	if err != nil || cost > math.MaxInt64 {
		return 0, false
	}
	return int64(cost), true
}

func CostMicroUSD(model string, u Usage) (int64, bool) {
	if ProviderOfModel(model) == ProviderOpenAI {
		return openAICost(model, u)
	}
	inp, out, ok := PricePerMTok(model)
	if !ok {
		return 0, false
	}
	n := func(v *int64) float64 {
		if v == nil || *v < 0 {
			return 0
		}
		return float64(*v)
	}
	total := n(u.InputTokens)*inp + n(u.OutputTokens)*out +
		n(u.CacheCreationInputTokens)*inp*1.25 +
		n(u.CacheReadInputTokens)*inp*CacheReadMultiplier(model)
	return int64(math.Round(total)), true
}
