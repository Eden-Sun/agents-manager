package claudeapi

import (
	"math"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
)

var geminiNow = time.Now

var geminiFlashPriceChange = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

func geminiPrice(model string, at time.Time) (input, output float64, ok bool) {
	switch strings.TrimSpace(model) {
	case "gemini-3.8-flash":
		if at.Before(geminiFlashPriceChange) {
			return 0.75, 3.75, true
		}
		return 1.50, 7.50, true
	case "gemini-4-hydrogen":
		return 1.50, 7.50, true
	case "gemini-transcribe-live-1":
		return 2.50, 15.00, true
	}
	return 0, 0, false
}

func PricePerMTok(model string) (input, output float64, ok bool) {
	m := strings.TrimSpace(model)
	switch {
	case strings.HasPrefix(m, "claude-haiku-5-5"):
		return 0.10, 0.50, true
	case strings.HasPrefix(m, "claude-sonnet-5"):
		return 2.0, 10.0, true
	case strings.HasPrefix(m, "claude-opus-5-5"), strings.HasPrefix(m, "claude-opus-5-6"):
		return 4.0, 20.0, true
	case strings.HasPrefix(m, "claude-fable-5-2"):
		return 8.0, 40.0, true
	case strings.HasPrefix(m, "claude-fable-5"):
		return 10.0, 50.0, true
	}
	if input, output, ok := geminiPrice(m, geminiNow()); ok {
		return input, output, true
	}
	return 0, 0, false
}

func CacheReadMultiplier(model string) float64 {
	m := strings.TrimSpace(model)
	switch {
	case strings.HasPrefix(m, "claude-fable-5-1"), strings.HasPrefix(m, "claude-fable-5-2"):
		return 0.025
	case strings.HasPrefix(m, "claude-opus-5-5"), strings.HasPrefix(m, "claude-sonnet-5-5"),
		strings.HasPrefix(m, "claude-opus-5-6"), strings.HasPrefix(m, "claude-sonnet-5-6"):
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

func geminiCost(model string, u Usage) (int64, bool) {
	input, output, ok := geminiPrice(model, geminiNow())
	if !ok {
		return 0, false
	}
	n := func(v *int64) float64 {
		if v == nil || *v < 0 {
			return 0
		}
		return float64(*v)
	}
	extra := n(u.CacheCreationInputTokens) + n(u.CacheReadInputTokens)
	if extra > 0 {
		return int64(math.Round((n(u.InputTokens)+extra)*input + n(u.OutputTokens)*output)), true
	}
	return int64(math.Round(n(u.InputTokens)*input + n(u.OutputTokens)*output)), true
}

const TranscriptionModel = "gpt-transcribe"

const transcriptionMicroUSDPerSecond = 75

func CostMicroUSD(model string, u Usage) (int64, bool) {
	if model == TranscriptionModel {
		if u.AudioSeconds == nil || *u.AudioSeconds < 0 || *u.AudioSeconds > 1e9 {
			return 0, false
		}
		return int64(math.Round(*u.AudioSeconds * transcriptionMicroUSDPerSecond)), true
	}
	if ProviderOfModel(model) == ProviderOpenAI {
		return openAICost(model, u)
	}
	if ProviderOfModel(model) == ProviderGemini {
		return geminiCost(model, u)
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
