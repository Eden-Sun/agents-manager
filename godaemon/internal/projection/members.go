package projection

import (
	"context"
	"errors"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

var (
	ErrProjectNotInConfig = errors.New("project not in config")
	ErrNoProject          = errors.New("no-project")
)

func projectEntry(cfg *config.Config, projectID string) *config.ProjectCfg {
	for i := range cfg.Projects {
		if id := cfg.Projects[i].ID; id != nil && *id == projectID {
			return &cfg.Projects[i]
		}
	}
	return nil
}

func (s *Service) AddBotEntry(ctx context.Context, projectID string, b config.BotCfg) error {
	return s.UpdateAndProject(ctx, func(cfg *config.Config) error {
		p := projectEntry(cfg, projectID)
		if p == nil {
			return ErrProjectNotInConfig
		}
		p.Bots = append(slices.Clip(p.Bots), b)
		return nil
	})
}

func (s *Service) AddBotEntryTracked(ctx context.Context, projectID string, b config.BotCfg) ([]byte, error) {
	change, err := s.updateAndProjectCapture(ctx, func(cfg *config.Config) error {
		p := projectEntry(cfg, projectID)
		if p == nil {
			return ErrProjectNotInConfig
		}
		for _, existing := range p.Bots {
			if b.ID != nil && existing.ID != nil && *b.ID == *existing.ID {
				return config.ErrConfigChangedOnDisk
			}
		}
		p.Bots = append(slices.Clip(p.Bots), b)
		return nil
	}, nil)
	return change.Written, err
}

func (s *Service) RemoveBotEntryIfUnchanged(ctx context.Context, projectID, botID string, expected []byte) error {
	if expected == nil {
		return config.ErrConfigChangedOnDisk
	}
	_, err := s.updateAndProjectCapture(ctx, func(cfg *config.Config) error {
		p := projectEntry(cfg, projectID)
		if p == nil {
			return nil
		}
		p.Bots = slices.DeleteFunc(slices.Clone(p.Bots), func(b config.BotCfg) bool { return b.ID != nil && *b.ID == botID })
		return nil
	}, expected)
	return err
}

func (s *Service) RemoveBotEntry(ctx context.Context, projectID, botID string) error {
	return s.UpdateAndProject(ctx, func(cfg *config.Config) error {
		p := projectEntry(cfg, projectID)
		if p == nil {
			return nil
		}
		p.Bots = slices.DeleteFunc(slices.Clone(p.Bots), func(b config.BotCfg) bool { return b.ID != nil && *b.ID == botID })
		return nil
	})
}

func (s *Service) SetBotForkFrom(ctx context.Context, projectID, botID string, forkFrom *string) error {
	return s.UpdateAndProject(ctx, func(cfg *config.Config) error {
		p := projectEntry(cfg, projectID)
		if p == nil {
			return ErrNoProject
		}
		for i := range p.Bots {
			if id := p.Bots[i].ID; id != nil && *id == botID {
				p.Bots[i].ForkFrom = forkFrom
				break
			}
		}
		return nil
	})
}
