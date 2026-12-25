package aiapi

import (
	"context"
	"math"
	"net/http"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/apicap"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const epoch = "1970-01-01T00:00:00.000Z"

func usd(micro int64) float64 { return float64(micro) / 1_000_000 }

func satAdd(a, b int64) int64 {
	sum := a + b
	switch {
	case a > 0 && b > 0 && sum < 0:
		return math.MaxInt64
	case a < 0 && b < 0 && sum >= 0:
		return math.MinInt64
	}
	return sum
}

func claudeSettings(rt *Runtime, r *http.Request) (map[string]any, error) {
	return rt.claudeSettings(r.Context())
}

func (rt *Runtime) claudeSettings(ctx context.Context) (map[string]any, error) {
	cfg, err := rt.fresh(ctx)
	if err != nil {
		return nil, err
	}
	uses := []any{}
	for _, d := range config.ClaudeAPIUses {
		s, _ := cfg.ClaudeUseState(d.ID)
		var legacy *string
		if d.LegacySection != "" {
			legacy = &d.LegacySection
		}
		uses = append(uses, map[string]any{
			"id": d.ID, "group": d.Group, "label": d.Label,
			"enabled": s.Enabled, "model": s.Model, "effort": s.Effort, "max_per_hour": s.MaxPerHour, "auto": s.Auto, "provider": s.Provider,
			"default_model": d.Model, "default_effort": d.Effort, "default_max_per_hour": d.MaxPerHour,
			"legacy_section": legacy,
		})
	}
	groups := []any{}
	for _, g := range config.ClaudeAPIGroups {
		s, _ := cfg.ClaudeGroupState(g.ID)
		groups = append(groups, map[string]any{
			"id": g.ID, "label": g.Label, "uses": g.Members,
			"enabled": s.Enabled, "model": s.Model, "effort": s.Effort, "max_per_hour": s.MaxPerHour, "auto": s.Auto, "provider": s.Provider,
			"openai_allowed": config.ClaudeAPIGroupAllowsOpenAI(g.ID),
			"gemini_allowed": config.ClaudeAPIGroupAllowsGemini(g.ID),
			"default_model":  g.Model, "default_effort": g.Effort, "default_max_per_hour": g.MaxPerHour,
			"retry_model": s.RetryModel, "default_retry_model": g.RetryModel,
		})
	}
	problem := rt.keyProblem(ctx, cfg.ClaudeAPI.KeyFile)
	return map[string]any{
		"enabled":     cfg.ClaudeAPI.Enabled,
		"key_present": problem == nil,
		"key_error":   problem,
		"models":      config.ClaudeAPIModels,
		"efforts":     config.ClaudeAPIEfforts,
		"openai":      rt.openAIStatus(ctx, cfg.OpenAIAPI),
		"gemini":      rt.geminiStatus(ctx, cfg.GeminiAPI),
		"groups":      groups,
		"uses":        uses,
	}, nil
}

func (rt *Runtime) openAIStatus(ctx context.Context, o config.OpenAICfg) map[string]any {
	problem := rt.keyProblem(ctx, o.KeyFile)
	var reason *string
	if !o.Enabled {
		s := "OpenAI 未啟用（[openai_api] enabled）"
		reason = &s
	} else if problem != nil {
		s := "OpenAI 未設定金鑰（" + *problem + "）"
		reason = &s
	}
	return map[string]any{
		"enabled": o.Enabled, "key_present": problem == nil,
		"available": reason == nil, "unavailable_reason": reason,
		"models": config.OpenAIUseModels, "efforts": config.OpenAIUseEfforts,
	}
}

func (rt *Runtime) geminiStatus(ctx context.Context, g config.GeminiCfg) map[string]any {
	problem := rt.keyProblem(ctx, g.KeyFile)
	var reason *string
	if !g.Enabled {
		s := "Gemini 未啟用（[gemini_api] enabled）"
		reason = &s
	} else if problem != nil {
		s := "Gemini 未設定金鑰（" + *problem + "）"
		reason = &s
	}
	return map[string]any{
		"enabled": g.Enabled, "key_present": problem == nil,
		"available": reason == nil, "unavailable_reason": reason,
		"models": config.GeminiUseModels, "efforts": config.GeminiUseEfforts,
	}
}

func geminiSettings(rt *Runtime, r *http.Request) (map[string]any, error) {
	return rt.geminiSettings(r.Context())
}

func (rt *Runtime) geminiSettings(ctx context.Context) (map[string]any, error) {
	cfg, err := rt.fresh(ctx)
	if err != nil {
		return nil, err
	}
	g := cfg.GeminiAPI
	now := time.Now().UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	since := monthStart.Format(time.RFC3339)
	bots, err := apicap.SpentSince(ctx, deps.DB(), claudeapi.ProviderGemini, since)
	if err != nil {
		bots = 0
	}
	from, ok := rstime.ParseRFC3339(since)
	if !ok {
		from, _ = rstime.ParseRFC3339(epoch)
	}
	var uses int64
	for _, e := range claudeapi.ReadProviderSpendSince(ctx, rt.Files, rt.DataDir, from, claudeapi.ProviderGemini) {
		uses += e.MicroUSD
	}
	problem := rt.keyProblem(ctx, g.KeyFile)
	out := map[string]any{
		"enabled":         g.Enabled,
		"key_file":        g.KeyFile,
		"key_present":     problem == nil,
		"key_error":       problem,
		"spent_month_usd": usd(satAdd(bots, uses)),
		"models":          config.GeminiUseModels,
		"efforts":         config.GeminiUseEfforts,
	}
	if exhausted := creditwatch.Since(creditwatch.ProviderGemini); exhausted != nil {
		out["credit_exhausted"] = true
		out["credit_exhausted_since"] = nowISO(*exhausted)
	} else {
		out["credit_exhausted"] = false
		out["credit_exhausted_since"] = nil
	}
	return out, nil
}

func claudeCap(rt *Runtime, r *http.Request) (map[string]any, error) {
	return rt.claudeCap(r.Context())
}

func (rt *Runtime) claudeCap(ctx context.Context) (map[string]any, error) {
	cfg, err := rt.stored()
	if err != nil {
		return nil, err
	}
	limits := apicap.LimitsOf(cfg.ClaudeAPI.APIBot)
	spent := 0.0
	if limits.TotalCapSince != nil {
		micro, err := apicap.SpentSince(ctx, deps.DB(), claudeapi.ProviderAnthropic, *limits.TotalCapSince)
		if err != nil {
			return nil, bad("query cap spent error: " + err.Error())
		}
		spent = usd(micro)
	}
	return apicap.Body(limits, spent), nil
}

func openAISettings(rt *Runtime, r *http.Request) (map[string]any, error) {
	return rt.openAISettings(r.Context())
}

func (rt *Runtime) openAISettings(ctx context.Context) (map[string]any, error) {
	cfg, err := rt.fresh(ctx)
	if err != nil {
		return nil, err
	}
	o := cfg.OpenAIAPI
	since := epoch
	if o.APIBot.TotalCapSince != nil {
		since = *o.APIBot.TotalCapSince
	}
	bots, err := apicap.SpentSince(ctx, deps.DB(), claudeapi.ProviderOpenAI, since)
	if err != nil {
		bots = 0
	}
	from, ok := rstime.ParseRFC3339(since)
	if !ok {
		from, _ = rstime.ParseRFC3339(epoch)
	}
	var uses int64
	for _, e := range claudeapi.ReadProviderSpendSince(ctx, rt.Files, rt.DataDir, from, claudeapi.ProviderOpenAI) {
		uses += e.MicroUSD
	}
	problem := rt.keyProblem(ctx, o.KeyFile)
	geminiAvailable := cfg.GeminiAPI.Enabled && rt.keyProblem(ctx, cfg.GeminiAPI.KeyFile) == nil
	return map[string]any{
		"enabled":     o.Enabled,
		"key_file":    o.KeyFile,
		"key_present": problem == nil,
		"key_error":   problem,
		"voice_input": map[string]any{
			"enabled":          o.VoiceInput.Enabled,
			"provider":         o.VoiceInput.EffectiveProvider(),
			"backup":           o.VoiceInput.EffectiveBackup(),
			"language":         o.VoiceInput.EffectiveLanguage(),
			"gemini_available": geminiAvailable,
			"openai_available": o.Enabled && problem == nil,
		},
		"api_bot": map[string]any{
			"total_cap_usd":          o.APIBot.TotalCapUSD,
			"total_cap_since":        o.APIBot.TotalCapSince,
			"max_turn_cost_microusd": o.APIBot.MaxTurnCostMicrousd,
		},
		"spent_usd":      usd(satAdd(bots, uses)),
		"spent_bots_usd": usd(bots),
		"spent_uses_usd": usd(uses),
	}, nil
}
