package config

import (
	"strings"
	"unicode"
)

type ShareCfg struct {
	Listen      *string `toml:"listen"`
	BaseURL     *string `toml:"base_url"`
	FoldersRoot *string `toml:"folders_root"`
}

func (s ShareCfg) IsDefault() bool {
	return s.Listen == nil && s.BaseURL == nil && s.FoldersRoot == nil
}

func (s ShareCfg) Base() (string, bool) {
	if s.BaseURL == nil {
		return "", false
	}
	b := strings.TrimRight(strings.TrimSpace(*s.BaseURL), "/")
	rest, ok := stripScheme(b)
	if !ok || rest == "" || strings.IndexFunc(rest, unicode.IsSpace) >= 0 || strings.ContainsAny(rest, "?#") {
		return "", false
	}
	return b, true
}

func stripScheme(b string) (string, bool) {
	if rest, ok := strings.CutPrefix(b, "https://"); ok {
		return rest, true
	}
	return strings.CutPrefix(b, "http://")
}
