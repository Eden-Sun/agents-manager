package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

type formalChildAuth struct {
	db     *db.Watched
	agents formalChildAgents
}

var _ auth.ChildAuthenticator = formalChildAuth{}

func (a formalChildAuth) ChildAuthWired() bool { return a.db != nil }

func (a formalChildAuth) AuthenticateChild(ctx context.Context, spawnID, token string) (string, string, int) {
	leave, ok := a.db.Enter(ctx)
	if !ok {
		return "", "", http.StatusServiceUnavailable
	}
	defer leave()
	pool := a.db.Pool()
	if pool == nil {
		return "", "", http.StatusServiceUnavailable
	}
	principal, status := relay.VerifyChild(ctx, pool, a.agents, spawnID, token)
	if principal == nil {
		return "", "", status
	}
	release, ok := a.db.Enter(ctx)
	if !ok {
		return "", "", http.StatusServiceUnavailable
	}
	defer release()
	if pool != a.db.Pool() {
		return "", "", http.StatusServiceUnavailable
	}
	return principal.ChildID, principal.ParentID, 0
}

type formalChildAgents struct{ dataDir string }

func (a formalChildAgents) AgentList(ctx context.Context, host, session string) ([]relay.ChildAgent, bool, error) {
	socket, err := a.socket(host, session)
	if err != nil {
		return nil, false, err
	}
	list, err := herdr.NewClient(socket).AgentListContext(ctx)
	if err != nil {
		return nil, false, err
	}
	if current, err := a.socket(host, session); err != nil || current != socket {
		return nil, false, errors.New("herdr session changed")
	}
	agents := make([]relay.ChildAgent, 0, len(list))
	for _, agent := range list {
		info := relay.ChildAgent{PaneID: agent.PaneID, TerminalID: agent.TerminalID}
		var session ports.HerdrAgentSession
		if json.Unmarshal(agent.AgentSession, &session) == nil && (session.Kind == nil || *session.Kind == "id") {
			if value := strings.TrimSpace(session.Value); value != "" {
				info.NativeSessionID = &value
			}
		}
		agents = append(agents, info)
	}
	return agents, true, nil
}

func (a formalChildAgents) socket(host, session string) (string, error) {
	if !validHerdrSession(session) {
		return "", errors.New("invalid herdr session")
	}
	if host == hosts.LocalHost {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return herdr.SessionSocket(home, session), nil
	}
	cfg, err := config.Load(a.dataDir)
	if err != nil {
		return "", err
	}
	for _, h := range cfg.Hosts {
		if h.Name == host && h.HerdrSession == session && validHerdrSession(host) {
			return formalForwardedSocket(a.dataDir, host)
		}
	}
	return "", errors.New("remote herdr session is unavailable")
}
