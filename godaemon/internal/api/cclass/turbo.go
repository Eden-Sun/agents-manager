package cclass

import (
	"context"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
)

type turboSettings struct {
	Enabled        bool         `json:"enabled"`
	Model          string       `json:"model"`
	SkipIdentities []string     `json:"skip_identities"`
	Counts         turbo.Counts `json:"counts"`
}

type turboChange struct {
	_              struct{}  `serde:"PutTurboSettings"`
	Enabled        *bool     `json:"enabled"`
	SkipIdentities *[]string `json:"skip_identities"`
}

func getTurbo(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	cfg, err := readConfig(ctx, q.rt)
	if err != nil {
		return nil, err
	}
	out := turboSettings{Enabled: cfg.Turbo.Enabled, Model: turbo.Model, SkipIdentities: []string{}}
	out.SkipIdentities = append(out.SkipIdentities, skipAccounts(ctx, q.rt, cfg.Turbo.SkipIdentities)...)
	if q.rt.Turbo != nil {
		if out.Counts, err = q.rt.Turbo.Counts(ctx); err != nil {
			return nil, up(err)
		}
	}
	return out, nil
}

func putTurbo(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	var input turboChange
	if err := axumjson.Body(q.Request, &input); err != nil {
		return nil, err
	}
	var skip []string
	if input.SkipIdentities != nil {
		skip = skipAccounts(ctx, q.rt, identityNames(*input.SkipIdentities))
	}
	if err := updateConfig(ctx, q.rt, func(cfg *config.Config) error {
		if input.Enabled != nil {
			cfg.Turbo.Enabled = *input.Enabled
		}
		if input.SkipIdentities != nil {
			cfg.Turbo.SkipIdentities = skip
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if q.rt.Turbo != nil {
		q.rt.Turbo.Changed()
	}
	return getTurbo(ctx, q)
}

func skipAccounts(ctx context.Context, rt *Runtime, names []string) []string {
	if rt.TurboSkip == nil || len(names) == 0 {
		return names
	}
	return rt.TurboSkip(ctx, names)
}

func identityNames(in []string) []string {
	var out []string
	for _, name := range in {
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}
