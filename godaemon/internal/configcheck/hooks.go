package configcheck

import "github.com/Eden-Sun/agents-manager/godaemon/internal/config"

type Hooks struct{}

func (Hooks) ValidateProjection(next config.Config) error { return Validate(next) }

func (Hooks) AuditExternalChange(string, config.Config, config.Config) {}

func (Hooks) AuditWrite(string, config.Config, config.Config) {}
