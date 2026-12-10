package config

import "log/slog"

const (
	AgyContextWindowDefault uint64 = 1_048_576
	AgyContextWindowMin     uint64 = 1
	AgyContextWindowMax     uint64 = 2_000_000
)

type AgyCfg struct {
	ContextWindowTokens uint64 `toml:"context_window_tokens"`
	SendNowSteer        bool   `toml:"send_now_steer"`
}

func DefaultAgyCfg() AgyCfg {
	return AgyCfg{ContextWindowTokens: AgyContextWindowDefault, SendNowSteer: true}
}

func (a *AgyCfg) clamp() {
	raw := a.ContextWindowTokens
	used := min(max(raw, AgyContextWindowMin), AgyContextWindowMax)
	if used != raw {
		slog.Warn("[agy] context_window_tokens 超出 1..=2000000，改用邊界值", "raw", raw, "used", used)
		a.ContextWindowTokens = used
	}
}
