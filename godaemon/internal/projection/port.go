package projection

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Port struct {
	Service *Service
	Mode    ports.Mode
}

var _ ports.ConfigProjection = Port{}

func (p Port) PortMode() ports.Mode { return p.Mode }

func (p Port) UpdateAndProject(ctx context.Context, fn func(cfg map[string]any) error) error {
	return p.Service.UpdateAndProject(ctx, func(c *config.Config) error {
		tree, err := config.Tree(*c)
		if err != nil {
			return err
		}
		if err := fn(tree); err != nil {
			return err
		}
		next, err := config.FromTree(tree)
		if err != nil {
			return err
		}
		*c = next
		return nil
	})
}
