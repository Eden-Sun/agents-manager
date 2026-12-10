package config

import (
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tomltext"
)

var (
	ownedServerKeys   = map[string]bool{"listen": true, "external_access": true, "herdr_session": true, "data_dir": true, "push_subject": true}
	ownedHostKeys     = map[string]bool{"daemon_url": true, "name": true, "ssh": true, "ssh_port": true, "ssh_opts": true, "herdr_session": true, "remote_path": true, "shared_session": true}
	ownedIdentityKeys = map[string]bool{"name": true, "kind": true, "host": true, "env": true, "args": true}
)

func Owned(path string) bool {
	parts := strings.Split(path, ".")
	switch parts[0] {
	case "server":
		return len(parts) == 1 || len(parts) == 2 && ownedServerKeys[parts[1]]
	case "hosts":
		return len(parts) == 1 || len(parts) == 2 && ownedHostKeys[parts[1]]
	case "identities":
		switch {
		case len(parts) == 1:
			return true
		case parts[1] == "env":
			return len(parts) <= 3
		}
		return len(parts) == 2 && ownedIdentityKeys[parts[1]]
	case "projects":
		return ownedProjectPath(parts[1:])
	}
	return false
}

type ownedDoc struct {
	Server     ServerCfg     `toml:"server"`
	Identities []IdentityCfg `toml:"identities,omitempty"`
	Hosts      []HostCfg     `toml:"hosts,omitempty"`
	Projects   []ProjectCfg  `toml:"projects,omitempty"`
}

func ownedView(c Config) ownedDoc {
	return ownedDoc{Server: c.Server, Identities: c.Identities, Hosts: c.Hosts, Projects: c.Projects}
}

func ownedText(c Config) (string, error) {
	return tomltext.Encode(ownedView(c))
}

func unowned(c Config) Config {
	c.Server = ServerCfg{}
	c.Identities = nil
	c.Hosts = nil
	c.Projects = nil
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

func renderUndo(base, undoFrom []byte, next Config) ([]byte, error) {
	if base == nil || undoFrom == nil {
		return renderOwned(base, next)
	}
	bots := map[string]map[string]bool{}
	for _, p := range next.Projects {
		if p.ID == nil {
			continue
		}
		bots[*p.ID] = map[string]bool{}
		for _, b := range p.Bots {
			if b.ID != nil {
				bots[*p.ID][*b.ID] = true
			}
		}
	}
	text, err := tomltext.Reinsert(string(base), string(undoFrom), "projects", "bots", func(parent, id string) bool {
		if parent == "" {
			return bots[id] != nil
		}
		return bots[parent][id]
	})
	if err != nil {
		return renderOwned(base, next)
	}
	if out, err := renderOwned([]byte(text), next); err == nil {
		return out, nil
	}
	return renderOwned(base, next)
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
	if !sameWritten(got, next) {
		return nil, fmt.Errorf("%w: merged config is not the edited config", ErrUnportedRewrite)
	}
	return []byte(merged), nil
}
