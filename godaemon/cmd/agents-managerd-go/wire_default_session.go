package main

import (
	"context"
	"fmt"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
)

var _ lcaux.DefaultSessionHerdr = defaultSessionHerdr{}

type defaultSessionHerdr struct{ c *core }

var errNoDefaultHerdr = fmt.Errorf("default herdr session is only reachable on a live port: %w", runwire.ErrNotWired)

func (h defaultSessionHerdr) client() (*herdr.Client, error) {
	cl := h.c.defaultHerdrClient(hostwire.DefaultSession)
	if cl == nil {
		return nil, errNoDefaultHerdr
	}
	return cl, nil
}

func (h defaultSessionHerdr) Ping(ctx context.Context) error {
	cl, err := h.client()
	if err != nil {
		return err
	}
	_, err = cl.PingContext(ctx)
	return err
}

func (h defaultSessionHerdr) AgentList(ctx context.Context) ([]herdr.AgentInfo, error) {
	cl, err := h.client()
	if err != nil {
		return nil, err
	}
	return cl.AgentListContext(ctx)
}

func (h defaultSessionHerdr) AgentGet(_ context.Context, target string) (*herdr.AgentInfo, error) {
	cl, err := h.client()
	if err != nil {
		return nil, err
	}
	return cl.AgentGet(target)
}

func (c *core) createImportedBot(ctx context.Context, projectID, botID, agentName, kind string, pickName func(map[string]struct{}) string) (string, error) {
	session := hostwire.DefaultSession
	used := map[string]struct{}{}
	picked := ""
	spec := apicore.NewBotCfg{ID: botID, Kind: kind, HerdrSession: &session}
	spec.PickName = func(inConfig func(string) bool) (string, error) {
		for {
			name := pickName(used)
			if !inConfig(name) {
				picked = name
				return name, nil
			}
			used[name] = struct{}{}
		}
	}
	created, err := apiConfigWriter{c}.CreateBot(ctx, projectID, spec)
	if err != nil {
		return "", err
	}
	if created.Name != "" {
		return created.Name, nil
	}
	return picked, nil
}

func wireDefaultSessionPeers(c *core, peers *runwire.Peers) {
	peers.DefaultHerdr = func() lcaux.DefaultSessionHerdr { return defaultSessionHerdr{c: c} }
	peers.CreateImportedBot = c.createImportedBot
}
