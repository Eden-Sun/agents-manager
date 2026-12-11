package promote

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

type Child struct {
	Persona     *string
	AutoApprove int64
	Identity    *string
	Env         map[string]string
}

func UserBotCfg(child Child, newID, name string, model, effort *string) config.BotCfg {
	id := newID
	var m *string
	if model != nil {
		c := runaux.CanonicalModel("claude", *model)
		m = &c
	}
	var e *string
	if effort != nil {
		v := *effort
		e = &v
	}
	return config.BotCfg{
		ManagerUse:  true,
		ID:          &id,
		Name:        name,
		Kind:        "claude",
		Model:       m,
		Effort:      e,
		Persona:     child.Persona,
		Args:        []string{},
		InjectHooks: true,
		AutoApprove: child.AutoApprove != 0,
		Identity:    child.Identity,
		Env:         child.Env,
	}
}
