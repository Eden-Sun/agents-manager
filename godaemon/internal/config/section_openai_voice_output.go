package config

import "slices"

const (
	DefaultVoiceOutputModel = "gpt-4o-mini-tts"
	DefaultVoiceOutputVoice = "coral"
	MinVoiceOutputSpeed     = 0.25
	MaxVoiceOutputSpeed     = 4.0
)

var (
	VoiceOutputModels = []string{"gpt-4o-mini-tts", "tts-1", "tts-1-hd"}
	VoiceOutputVoices = []string{"alloy", "ash", "ballad", "coral", "echo", "fable", "nova", "onyx", "sage", "shimmer", "verse"}
)

type VoiceOutputCfg struct {
	Enabled bool    `toml:"enabled"`
	Voice   string  `toml:"voice"`
	Model   string  `toml:"model"`
	Speed   float64 `toml:"speed"`
}

func DefaultVoiceOutputCfg() VoiceOutputCfg {
	return VoiceOutputCfg{Voice: DefaultVoiceOutputVoice, Model: DefaultVoiceOutputModel, Speed: 1}
}

func ValidVoiceOutputSpeed(v float64) bool {
	return v >= MinVoiceOutputSpeed && v <= MaxVoiceOutputSpeed
}

func (v VoiceOutputCfg) Normalized() VoiceOutputCfg {
	d := DefaultVoiceOutputCfg()
	if !slices.Contains(VoiceOutputModels, v.Model) {
		v.Model = d.Model
	}
	if !slices.Contains(VoiceOutputVoices, v.Voice) {
		v.Voice = d.Voice
	}
	if !ValidVoiceOutputSpeed(v.Speed) {
		v.Speed = d.Speed
	}
	return v
}
