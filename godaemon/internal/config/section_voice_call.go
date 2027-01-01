package config

type VoiceCallCfg struct {
	Greet        bool `toml:"greet"`
	LanguageRule bool `toml:"language_rule"`
}

func DefaultVoiceCallCfg() VoiceCallCfg { return VoiceCallCfg{Greet: true, LanguageRule: true} }
