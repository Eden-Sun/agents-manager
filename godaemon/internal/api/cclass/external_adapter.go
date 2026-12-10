package cclass

import (
	"context"

	extaccess "github.com/Eden-Sun/agents-manager/godaemon/internal/server/external"
)

type ExternalService struct {
	*extaccess.Access
}

func (a ExternalService) Settings(ctx context.Context) ExternalSettings {
	s := a.Access.Settings(ctx)
	return ExternalSettings{Enabled: s.Enabled, Available: s.Available, URLs: s.URLs}
}

var _ ExternalAccess = ExternalService{}
