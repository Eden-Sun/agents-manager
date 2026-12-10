package config

import (
	"strings"
	"unicode"
)

const PreviewProxyPort uint16 = 7800

type PreviewCfg struct {
	ProxyPort     *uint16 `toml:"proxy_port"`
	PublicBaseURL *string `toml:"public_base_url"`
}

func (p PreviewCfg) IsDefault() bool { return p.ProxyPort == nil && p.PublicBaseURL == nil }

func (p PreviewCfg) Port() uint16 {
	if p.ProxyPort != nil && *p.ProxyPort != 0 {
		return *p.ProxyPort
	}
	return PreviewProxyPort
}

func (p PreviewCfg) Base() (string, bool) {
	if p.PublicBaseURL == nil {
		return "", false
	}
	b := strings.TrimRight(strings.TrimSpace(*p.PublicBaseURL), "/")
	rest, ok := stripScheme(b)
	if !ok || rest == "" || strings.ContainsAny(rest, "/?#@") || strings.IndexFunc(rest, unicode.IsSpace) >= 0 {
		return "", false
	}
	return b, true
}
