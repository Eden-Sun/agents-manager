package aiapi

import (
	"context"
	"net/http"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/speech"
)

func voiceOutputSettings(rt *Runtime, r *http.Request) (map[string]any, error) {
	return rt.voiceOutputSettings(r.Context())
}

func (rt *Runtime) voiceOutputSettings(ctx context.Context) (map[string]any, error) {
	cfg, err := rt.fresh(ctx)
	if err != nil {
		return nil, err
	}
	status := rt.openAIStatus(ctx, cfg.OpenAIAPI)
	v := cfg.OpenAIAPI.VoiceOutput.Normalized()
	return map[string]any{
		"enabled":            cfg.OpenAIAPI.VoiceOutput.Enabled,
		"available":          status["available"],
		"unavailable_reason": status["unavailable_reason"],
		"voice":              v.Voice,
		"model":              v.Model,
		"speed":              v.Speed,
		"voices":             config.VoiceOutputVoices,
		"models":             config.VoiceOutputModels,
		"min_speed":          config.MinVoiceOutputSpeed,
		"max_speed":          config.MaxVoiceOutputSpeed,
		"max_chars":          speech.MaxChars,
	}, nil
}

type voiceOutputBody struct {
	_       struct{} `serde:"PutVoiceOutputSettings"`
	Enabled *bool    `json:"enabled" serde:"default"`
	Voice   *string  `json:"voice" serde:"default"`
	Model   *string  `json:"model" serde:"default"`
	Speed   *float64 `json:"speed" serde:"default"`
}

func (b voiceOutputBody) problem() string {
	switch {
	case b.Voice != nil && !slices.Contains(config.VoiceOutputVoices, *b.Voice):
		return "invalid_voice"
	case b.Model != nil && !slices.Contains(config.VoiceOutputModels, *b.Model):
		return "invalid_model"
	case b.Speed != nil && !config.ValidVoiceOutputSpeed(*b.Speed):
		return "invalid_speed"
	}
	return ""
}

func (b voiceOutputBody) apply(v *config.VoiceOutputCfg) {
	if b.Enabled != nil {
		v.Enabled = *b.Enabled
	}
	if b.Voice != nil {
		v.Voice = *b.Voice
	}
	if b.Model != nil {
		v.Model = *b.Model
	}
	if b.Speed != nil {
		v.Speed = *b.Speed
	}
}

func putVoiceOutputSettings(rt *Runtime, r *http.Request) (map[string]any, error) {
	var in voiceOutputBody
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if reason := in.problem(); reason != "" {
		return nil, badReason(reason)
	}
	ctx := context.WithoutCancel(r.Context())
	if err := rt.update(ctx, func(c *config.Config) { in.apply(&c.OpenAIAPI.VoiceOutput) }); err != nil {
		return nil, err
	}
	return rt.voiceOutputSettings(ctx)
}
