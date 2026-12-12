package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	defaultProjectMode    = "parent_child"
	DeputyMinAfterSec     = 60
	DeputyDefaultAfterSec = 180
)

type ProjectCfg struct {
	ID                 *string        `toml:"id,omitempty"`
	Path               string         `toml:"path"`
	Label              string         `toml:"label"`
	Mode               *string        `toml:"mode,omitempty"`
	RolePolicy         map[string]any `toml:"role_policy,omitempty"`
	Deputy             *DeputyCfg     `toml:"deputy,omitempty"`
	SpecialistDispatch bool           `toml:"specialist_dispatch,omitdefault=true"`
	Host               *string        `toml:"host,omitempty"`
	Bots               []BotCfg       `toml:"bots"`
	HandedOffTo        *string        `toml:"handed_off_to,omitempty"`
}

type DeputyCfg struct {
	BotID    string `toml:"bot_id"`
	AfterSec uint32 `toml:"after_sec"`
}

type BotCfg struct {
	ID                *string           `toml:"id,omitempty"`
	Name              string            `toml:"name"`
	Kind              string            `toml:"kind"`
	Role              *string           `toml:"role,omitempty"`
	Track             *string           `toml:"track,omitempty"`
	RuntimeOverride   *map[string]any   `toml:"runtime_override,omitempty"`
	ManagerUse        bool              `toml:"manager_use"`
	AutoLowPriority   *bool             `toml:"auto_low_priority,omitempty"`
	Model             *string           `toml:"model,omitempty"`
	Effort            *string           `toml:"effort,omitempty"`
	Fast              bool              `toml:"fast,omitempty"`
	Persona           *string           `toml:"persona,omitempty"`
	Args              []string          `toml:"args"`
	Autostart         bool              `toml:"autostart"`
	InjectHooks       bool              `toml:"inject_hooks"`
	AutoApprove       bool              `toml:"auto_approve"`
	Identity          *string           `toml:"identity,omitempty"`
	Env               map[string]string `toml:"env,omitempty"`
	HerdrSession      *string           `toml:"herdr_session,omitempty"`
	CreateRequestID   *string           `toml:"create_request_id,omitempty"`
	CreateFingerprint *string           `toml:"create_fingerprint,omitempty"`
	ForkFrom          *string           `toml:"fork_from,omitempty"`
	WebSearch         bool              `toml:"web_search,omitempty"`
	WebFetch          bool              `toml:"web_fetch,omitempty"`
}

func NewProject(path, label string) ProjectCfg {
	mode, host := defaultProjectMode, localHost
	return ProjectCfg{Path: path, Label: label, Mode: &mode, Host: &host, SpecialistDispatch: true}
}

func NewBot(name, kind string) BotCfg {
	return BotCfg{Name: name, Kind: kind, ManagerUse: true, InjectHooks: true, AutoApprove: true}
}

func (p ProjectCfg) ModeOrDefault() string {
	if p.Mode == nil {
		return defaultProjectMode
	}
	return *p.Mode
}

func (p ProjectCfg) HostOrDefault() string {
	if p.Host == nil {
		return localHost
	}
	return *p.Host
}

func (p *ProjectCfg) ClearInvalidDeputy() bool {
	if p.Deputy == nil {
		return false
	}
	ok := false
	if p.ModeOrDefault() == "expert" {
		for _, b := range p.Bots {
			if b.ID != nil && *b.ID == p.Deputy.BotID && b.Role != nil && (*b.Role == "advisor" || *b.Role == "specialist") {
				ok = true
			}
		}
	}
	if !ok {
		p.Deputy = nil
	}
	return !ok
}

func checkRuntimeOverrides(tree map[string]any) error {
	invalid := func(row map[string]any) bool {
		value, present := row["runtime_override"]
		_, table := value.(map[string]any)
		return present && !table
	}
	projects, _ := normalizeTree(tree["projects"]).([]any)
	for i, row := range projects {
		project, _ := row.(map[string]any)
		label, _ := project["label"].(string)
		if invalid(project) {
			return fmt.Errorf("projects[%d].runtime_override must be a table (project %q)", i, label)
		}
		bots, _ := project["bots"].([]any)
		for j, entry := range bots {
			bot, _ := entry.(map[string]any)
			if invalid(bot) {
				name, _ := bot["name"].(string)
				return fmt.Errorf("projects[%d].bots[%d].runtime_override must be a table (project %q, bot %q)", i, j, label, name)
			}
		}
	}
	return nil
}

func projectDefaults(raw []byte, cfg *Config) error {
	var given struct {
		Projects []struct {
			Path               *string `toml:"path"`
			Label              *string `toml:"label"`
			SpecialistDispatch *bool   `toml:"specialist_dispatch"`
			Deputy             *struct {
				BotID    *string `toml:"bot_id"`
				AfterSec *int64  `toml:"after_sec"`
			} `toml:"deputy"`
			Bots []struct {
				Name        *string `toml:"name"`
				Kind        *string `toml:"kind"`
				ManagerUse  *bool   `toml:"manager_use"`
				InjectHooks *bool   `toml:"inject_hooks"`
				AutoApprove *bool   `toml:"auto_approve"`
			} `toml:"bots"`
		} `toml:"projects"`
	}
	if _, err := toml.Decode(string(raw), &given); err != nil {
		return err
	}
	for i := range cfg.Projects {
		p, g := &cfg.Projects[i], given.Projects[i]
		if g.Path == nil {
			return errors.New("missing field `path`")
		}
		if g.Label == nil {
			return errors.New("missing field `label`")
		}
		if p.Mode == nil {
			mode := defaultProjectMode
			p.Mode = &mode
		}
		if p.Host == nil {
			host := localHost
			p.Host = &host
		}
		if g.SpecialistDispatch == nil {
			p.SpecialistDispatch = true
		}
		if g.Deputy != nil {
			if g.Deputy.BotID == nil {
				return errors.New("missing field `bot_id`")
			}
			if g.Deputy.AfterSec == nil {
				p.Deputy.AfterSec = DeputyDefaultAfterSec
			}
		}
		for j := range p.Bots {
			b, gb := &p.Bots[j], g.Bots[j]
			if gb.Name == nil {
				return errors.New("missing field `name`")
			}
			if gb.Kind == nil {
				return errors.New("missing field `kind`")
			}
			b.ManagerUse = gb.ManagerUse == nil || *gb.ManagerUse
			b.InjectHooks = gb.InjectHooks == nil || *gb.InjectHooks
			b.AutoApprove = gb.AutoApprove == nil || *gb.AutoApprove
		}
	}
	canonicalProjects(cfg)
	return nil
}

func canonicalProjects(cfg *Config) {
	if len(cfg.Projects) == 0 {
		cfg.Projects = nil
	}
	for i := range cfg.Projects {
		p := &cfg.Projects[i]
		if len(p.Bots) == 0 {
			p.Bots = nil
		}
		if len(p.RolePolicy) == 0 {
			p.RolePolicy = nil
		} else {
			p.RolePolicy = JSONValue(p.RolePolicy).(map[string]any)
		}
		for j := range p.Bots {
			b := &p.Bots[j]
			if len(b.Args) == 0 {
				b.Args = nil
			}
			if len(b.Env) == 0 {
				b.Env = nil
			}
			if b.RuntimeOverride != nil {
				v := JSONValue(*b.RuntimeOverride).(map[string]any)
				b.RuntimeOverride = &v
			}
		}
	}
}

func JSONValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			if e != nil {
				out[k] = JSONValue(e)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = JSONValue(e)
		}
		return out
	case []map[string]any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = JSONValue(e)
		}
		return out
	case time.Time:
		return map[string]any{"$__toml_private_datetime": datetimeText(x)}
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case uint32:
		return int64(x)
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x)
		}
		return float64(x)
	}
	return v
}

func datetimeText(t time.Time) string {
	format := "2006-01-02T15:04:05.999999999Z07:00"
	if local, ok := strings.CutSuffix(t.Location().String(), "-local"); ok {
		format = map[string]string{"datetime": "2006-01-02T15:04:05.999999999", "date": "2006-01-02", "time": "15:04:05.999999999"}[local]
	}
	return t.Format(format)
}

var (
	ownedProjectKeys = map[string]bool{"id": true, "path": true, "label": true, "mode": true, "role_policy": true, "deputy": true, "specialist_dispatch": true, "host": true, "bots": true, "handed_off_to": true}
	ownedDeputyKeys  = map[string]bool{"bot_id": true, "after_sec": true}
	ownedBotKeys     = map[string]bool{"id": true, "name": true, "kind": true, "role": true, "track": true, "runtime_override": true, "manager_use": true, "auto_low_priority": true, "model": true, "effort": true, "fast": true, "persona": true, "args": true, "autostart": true, "inject_hooks": true, "auto_approve": true, "identity": true, "env": true, "herdr_session": true, "create_request_id": true, "create_fingerprint": true, "fork_from": true, "web_search": true, "web_fetch": true}
)

func ownedProjectPath(parts []string) bool {
	if len(parts) == 0 {
		return true
	}
	switch parts[0] {
	case "role_policy":
		return true
	case "deputy":
		return len(parts) == 1 || len(parts) == 2 && ownedDeputyKeys[parts[1]]
	case "bots":
		return ownedBotPath(parts[1:])
	}
	return len(parts) == 1 && ownedProjectKeys[parts[0]]
}

func ownedBotPath(parts []string) bool {
	if len(parts) == 0 {
		return true
	}
	switch parts[0] {
	case "runtime_override":
		return true
	case "env":
		return len(parts) <= 2
	}
	return len(parts) == 1 && ownedBotKeys[parts[0]]
}

const DefaultHerdrSession = defaultHerdrSession
