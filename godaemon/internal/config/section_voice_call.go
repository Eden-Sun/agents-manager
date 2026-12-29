package config

type VoiceCallCfg struct {
	Greet bool `toml:"greet"`
}

func DefaultVoiceCallCfg() VoiceCallCfg { return VoiceCallCfg{Greet: true} }
