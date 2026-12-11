package promote

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

type ChildSettings struct {
	Persona     *string
	AutoApprove bool
	Identity    *string
	Env         map[string]string
}

func UserBotCfg(child ChildSettings, newID, name string, model, effort *string) config.BotCfg {
	id := newID
	var m *string
	if model != nil {
		c := runaux.CanonicalModel("claude", *model)
		m = &c
	}
	return config.BotCfg{
		ID:          &id,
		Name:        name,
		Kind:        "claude",
		ManagerUse:  true,
		Model:       m,
		Effort:      effort,
		Persona:     child.Persona,
		Args:        []string{},
		Autostart:   false,
		InjectHooks: true,
		AutoApprove: child.AutoApprove,
		Identity:    child.Identity,
		Env:         child.Env,
	}
}
