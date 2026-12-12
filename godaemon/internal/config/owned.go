package config

import (
	"fmt"
	"log/slog"
	"maps"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/tomltext"
)

var (
	ownedServerKeys   = map[string]bool{"listen": true, "external_access": true, "herdr_session": true, "data_dir": true, "push_subject": true}
	ownedHostKeys     = map[string]bool{"daemon_url": true, "name": true, "ssh": true, "ssh_port": true, "ssh_opts": true, "herdr_session": true, "remote_path": true, "shared_session": true}
	ownedIdentityKeys = map[string]bool{"name": true, "kind": true, "host": true, "env": true, "args": true}
	ownedFlatKeys     = map[string]map[string]bool{
		"agents":  {"model_mode": true, "instructions_file": true, "user_time_zone": true, "fleet_operators": true},
		"updates": {"auto": true},
		"codex":   {"instant_interrupt": true, "stop_hook": true},
		"claude":  {"exclude_dynamic_system_prompt": true},
		"judge": {"enabled": true, "projects": true, "key_file": true, "endpoint": true, "model": true,
			"timeout_ms": true, "max_per_hour": true, "translate_min_probability": true},
		"release_triage": {"publish": true, "gh_bin": true, "repo": true, "project_ids": true},
	}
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
	case "build":
		return ownedBuildPath(parts[1:])
	}
	if keys, ok := ownedFlatKeys[parts[0]]; ok {
		return len(parts) == 1 || len(parts) == 2 && keys[parts[1]]
	}
	return false
}

type ownedDoc struct {
	Server     ServerCfg     `toml:"server"`
	Identities []IdentityCfg `toml:"identities,omitempty"`
	Hosts      []HostCfg     `toml:"hosts,omitempty"`
	Projects   []ProjectCfg  `toml:"projects"`
	Build      BuildCfg      `toml:"build"`
	Triage     *triageDoc    `toml:"release_triage,omitempty"`
	Judge      *judgeDoc     `toml:"judge,omitempty"`
	Agents     *agentsDoc    `toml:"agents,omitempty"`
	Codex      *CodexCfg     `toml:"codex,omitempty"`
	Claude     *ClaudeCfg    `toml:"claude,omitempty"`
	Updates    *UpdatesCfg   `toml:"updates,omitempty"`
}

type judgeDoc struct {
	Enabled                 bool     `toml:"enabled"`
	Projects                []string `toml:"projects,omitempty"`
	KeyFile                 string   `toml:"key_file"`
	Endpoint                string   `toml:"endpoint"`
	Model                   string   `toml:"model"`
	TimeoutMS               uint64   `toml:"timeout_ms"`
	MaxPerHour              uint32   `toml:"max_per_hour"`
	TranslateMinProbability float64  `toml:"translate_min_probability"`
}

type triageDoc struct {
	Publish    bool     `toml:"publish"`
	GhBin      *string  `toml:"gh_bin,omitempty"`
	Repo       *string  `toml:"repo,omitempty"`
	ProjectIDs []string `toml:"project_ids,omitempty"`
}

type agentsDoc struct {
	ModelMode        string   `toml:"model_mode"`
	InstructionsFile *string  `toml:"instructions_file,omitempty"`
	UserTimeZone     *string  `toml:"user_time_zone,omitempty"`
	FleetOperators   []string `toml:"fleet_operators,omitempty"`
}

func unlessDefault[T any](v, def T) *T {
	if sameValue(v, def) {
		return nil
	}
	return &v
}

func ownedView(c Config) ownedDoc {
	d := DefaultConfig()
	doc := ownedDoc{Server: c.Server, Identities: c.Identities, Hosts: c.Hosts, Projects: c.Projects, Build: c.Build,
		Codex: unlessDefault(c.Codex, d.Codex), Claude: unlessDefault(c.Claude, d.Claude)}
	if len(c.Updates.Auto) > 0 {
		doc.Updates = &c.Updates
	}
	if j := unlessDefault(c.Judge, d.Judge); j != nil {
		v := judgeDoc(*j)
		doc.Judge = &v
	}
	if r := unlessDefault(c.ReleaseTriage, d.ReleaseTriage); r != nil {
		v := triageDoc(*r)
		doc.Triage = &v
	}
	a := c.Agents
	if a.ModelMode != d.Agents.ModelMode || a.InstructionsFile != nil || len(a.Projects) > 0 || a.UserTimeZone != nil || len(a.FleetOperators) > 0 {
		doc.Agents = &agentsDoc{ModelMode: a.ModelMode, InstructionsFile: a.InstructionsFile, UserTimeZone: a.UserTimeZone, FleetOperators: a.FleetOperators}
	}
	return doc
}

func ownedText(c Config) (string, error) {
	return tomltext.Encode(ownedView(c))
}

func unowned(c Config) Config {
	c.Server = ServerCfg{}
	c.Identities = nil
	c.Hosts = nil
	c.Projects = nil
	c.Build = BuildCfg{}
	c.Agents = AgentsConfig{Projects: c.Agents.Projects}
	c.Codex, c.Claude, c.Updates = CodexCfg{}, ClaudeCfg{}, UpdatesCfg{}
	c.Judge, c.ReleaseTriage = JudgeCfg{}, ReleaseTriageCfg{}
	return c
}

func withUnownedOf(from, c Config) Config {
	from.Server, from.Identities, from.Hosts, from.Projects = c.Server, c.Identities, c.Hosts, c.Projects
	from.Build = c.Build
	c.Agents.Projects = from.Agents.Projects
	from.Agents, from.Codex, from.Claude, from.Updates = c.Agents, c.Codex, c.Claude, c.Updates
	from.Judge, from.ReleaseTriage = c.Judge, c.ReleaseTriage
	return from
}
func render(base, undoFrom, seen []byte, next Config) ([]byte, error) {
	if base == nil {
		return rewrite(next, seen)
	}
	plain, err := ownedText(next)
	if err != nil {
		return nil, err
	}
	keep, err := keeper(base)
	if err != nil {
		return nil, err
	}
	start := string(base)
	var undone *tomltext.Undone
	if undoFrom != nil {
		keepUndone, err := keeper(undoFrom)
		if err != nil {
			return nil, err
		}
		undone = &tomltext.Undone{Text: string(undoFrom), Owned: keepUndone}
		start, err = reinsertRows(base, undoFrom, next)
		if err != nil {
			start = ""
		}
	}
	if start != "" {
		if merged, err := tomltext.Merge(start, plain, keep); err == nil && parsesTo(merged, next) {
			return []byte(merged), nil
		}
	}
	merged, err := tomltext.MergeTree(string(base), plain, keep, undone)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnportedRewrite, err)
	}
	if parsesTo(merged, next) {
		return []byte(merged), nil
	}
	text, err := rewrite(next, base)
	if err != nil {
		return nil, err
	}
	slog.Warn("config.toml: could not apply the change in place; rewrote the whole file (comments and unknown keys are lost)")
	return text, nil
}

func rewrite(next Config, seen []byte) ([]byte, error) {
	text, err := fullText(next, seen)
	if err != nil {
		return nil, err
	}
	next.HostBaseline = HostBaselineCfg{Sync: maps.Clone(next.HostBaseline.Sync)}
	for host, mode := range next.HostBaseline.Sync {
		if mode == HostBaselineInvalid {
			next.HostBaseline.Sync[host] = HostBaselineOff
		}
	}
	if !parsesTo(text, next) {
		return nil, fmt.Errorf("%w: the rewritten config is not the edited config", ErrUnportedRewrite)
	}
	return []byte(text), nil
}

func parsesTo(text string, want Config) bool {
	got, err := Parse([]byte(text))
	return err == nil && Equal(got, want)
}

func keeper(text []byte) (func(string) bool, error) {
	unknown, err := unknownKeys(text)
	if err != nil {
		return nil, err
	}
	return func(path string) bool { return Owned(path) && !unknown[path] }, nil
}

func reinsertRows(base, undoFrom []byte, next Config) (string, error) {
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
	return tomltext.Reinsert(string(base), string(undoFrom), "projects", "bots", func(parent, id string) bool {
		if parent == "" {
			return bots[id] != nil
		}
		return bots[parent][id]
	})
}
