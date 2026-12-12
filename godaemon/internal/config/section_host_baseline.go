package config

import (
	"fmt"
	"log/slog"
	"slices"
	"sync"
)

type HostBaselineSyncMode int

const (
	HostBaselineOff HostBaselineSyncMode = iota
	HostBaselineAsk
	HostBaselineAuto
	HostBaselineInvalid
)

func (m HostBaselineSyncMode) String() string {
	switch m {
	case HostBaselineAsk:
		return "ask"
	case HostBaselineAuto:
		return "auto"
	case HostBaselineOff, HostBaselineInvalid:
	}
	return "off"
}

func (m HostBaselineSyncMode) MarshalText() ([]byte, error) { return []byte(m.String()), nil }

func (m *HostBaselineSyncMode) UnmarshalTOML(v any) error {
	s, ok := v.(string)
	if !ok {
		return fmt.Errorf("invalid type: %s, expected a string", serdeUnexpected(v))
	}
	switch s {
	case "off":
		*m = HostBaselineOff
	case "ask":
		*m = HostBaselineAsk
	case "auto":
		*m = HostBaselineAuto
	default:
		*m = HostBaselineInvalid
	}
	return nil
}

func serdeUnexpected(v any) string {
	switch x := v.(type) {
	case int64:
		return fmt.Sprintf("integer `%d`", x)
	case float64:
		return fmt.Sprintf("floating point `%v`", x)
	case bool:
		return fmt.Sprintf("boolean `%v`", x)
	case []any, []map[string]any:
		return "sequence"
	case map[string]any:
		return "map"
	}
	return fmt.Sprintf("%v", v)
}

type HostBaselineCfg struct {
	Sync map[string]HostBaselineSyncMode `toml:"sync"`
}

func (c Config) hostBaselineKnown(name string) bool {
	return name == localHost || slices.ContainsFunc(c.Hosts, func(h HostCfg) bool { return h.Name == name })
}

func (c Config) HostBaselineMode(host string) HostBaselineSyncMode {
	if !c.hostBaselineKnown(host) {
		return HostBaselineOff
	}
	switch m := c.HostBaseline.Sync[host]; m {
	case HostBaselineAuto, HostBaselineAsk:
		return m
	case HostBaselineOff, HostBaselineInvalid:
	}
	return HostBaselineOff
}

func (c Config) hostBaselineKeys() []string {
	keys := make([]string, 0, len(c.HostBaseline.Sync))
	for k := range c.HostBaseline.Sync {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (c Config) HostBaselineOrphanSyncKeys() []string {
	out := []string{}
	for _, k := range c.hostBaselineKeys() {
		if !c.hostBaselineKnown(k) {
			out = append(out, k)
		}
	}
	return out
}

func (c Config) HostBaselineWarnings() []string {
	var out []string
	for _, host := range c.hostBaselineKeys() {
		switch mode := c.HostBaseline.Sync[host]; {
		case !c.hostBaselineKnown(host):
			out = append(out, fmt.Sprintf("[host_baseline.sync] `%s` 不是 local 或 [[hosts]] 的主機名：忽略（當 off）", host))
		case mode == HostBaselineAuto:
			out = append(out, fmt.Sprintf("[host_baseline.sync] `%s` = \"auto\"：階段 3a 只開放手動確認，當 \"ask\"", host))
		case mode == HostBaselineInvalid:
			out = append(out, fmt.Sprintf("[host_baseline.sync] `%s` 的值不是 off／ask／auto：當 off", host))
		}
	}
	return out
}

var hostBaselineSeen = struct {
	sync.Mutex
	m map[string]bool
}{m: map[string]bool{}}

func WarnHostBaselineOnce(c Config) int {
	hostBaselineSeen.Lock()
	defer hostBaselineSeen.Unlock()
	logged := 0
	for _, w := range c.HostBaselineWarnings() {
		if !hostBaselineSeen.m[w] {
			hostBaselineSeen.m[w] = true
			slog.Warn(w)
			logged++
		}
	}
	return logged
}
