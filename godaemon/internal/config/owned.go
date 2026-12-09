package config

import (
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"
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

func unowned(c Config) Config {
	c.Server = ServerCfg{}
	c.Identities = nil
	c.Hosts = nil
	return c
}

func unknownKeys(raw []byte) (map[string]bool, error) {
	var c Config
	md, err := toml.Decode(string(raw), &c)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, k := range md.Undecoded() {
		out[strings.Join(k, ".")] = true
	}
	return out, nil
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
	unknown, err := unknownKeys(base)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnportedRewrite, err)
	}
	keep := func(path string) bool { return Owned(path) && !unknown[path] }
	merged, err := tomltext.Merge(string(base), plain, keep)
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
	return []byte(merged), nil
}
