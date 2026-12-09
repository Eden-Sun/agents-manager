package config

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/tomltext"
)

var ownedSections = map[string]bool{
	"server":     true,
	"identities": true,
	"hosts":      true,
}

func Owned(path string) bool {
	first, _, _ := strings.Cut(path, ".")
	return ownedSections[first]
}

type ownedDoc struct {
	Server     ServerCfg     `toml:"server"`
	Identities []IdentityCfg `toml:"identities,omitempty"`
	Hosts      []HostCfg     `toml:"hosts,omitempty"`
}

func ownedView(c Config) ownedDoc {
	return ownedDoc{Server: c.Server, Identities: c.Identities, Hosts: c.Hosts}
}

func ownedText(c Config) (string, error) {
	return tomltext.Encode(ownedView(c))
}

func renderOwned(base []byte, next Config) ([]byte, error) {
	if base == nil {
		return nil, fmt.Errorf("%w: config.toml 不存在時整份產生設定尚未移植", ErrUnportedRewrite)
	}
	if _, err := Parse(base); err != nil {
		return nil, fmt.Errorf("%w: config.toml 無法解析，Go 尚不能整份重寫：%v", ErrUnportedRewrite, err)
	}
	plain, err := ownedText(next)
	if err != nil {
		return nil, err
	}
	merged, err := tomltext.Merge(string(base), plain, Owned)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnportedRewrite, err)
	}
	got, err := Parse([]byte(merged))
	if err != nil {
		return nil, fmt.Errorf("%w: merged config does not parse: %v", ErrUnportedRewrite, err)
	}
	gotText, err := ownedText(got)
	if err != nil {
		return nil, err
	}
	wantText, err := ownedText(next)
	if err != nil {
		return nil, err
	}
	if gotText != wantText {
		return nil, fmt.Errorf("%w: merged config does not match the owned sections", ErrUnportedRewrite)
	}
	return bytes.Clone([]byte(merged)), nil
}
