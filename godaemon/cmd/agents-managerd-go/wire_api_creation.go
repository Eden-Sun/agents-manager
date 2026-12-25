package main

import (
	"context"
	"slices"
	"strings"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/identityfence"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

type apiCreation struct {
	shareCreation
}

var _ apicore.BotCreation = apiCreation{}

func (a apiCreation) OpenAIConfigured(ctx context.Context) (string, bool) {
	cfg, err := a.c.hosts.cfg.Get()
	if err != nil {
		return err.Error(), false
	}
	keys := a.c.keyStore()
	if err := openai.Configured(cfg.OpenAIAPI, func(path string) error {
		_, err := keys.ReadKey(ctx, path)
		return err
	}); err != nil {
		return err.Error(), false
	}
	return "", true
}

func (a apiCreation) KindDisabled(ctx context.Context, host, kind string) bool {
	return runwire.KindPrefs{Store: a.c.store}.KindDisabled(ctx, host, kind)
}

func (c *core) identityOn(host, name string) (tools.Identity, bool) {
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		return tools.Identity{}, false
	}
	ht, known := c.hosts.tools.Snapshot(host)
	return tools.IdentityForHost(tools.IdentitiesForHost(cfg.Identities, host, ht.ShellIdentities, known), name)
}

func (a apiCreation) IdentityKind(_ context.Context, host, name string) (string, bool) {
	id, ok := a.c.identityOn(host, name)
	if !ok {
		return "", false
	}
	return id.Kind, true
}

func (a apiCreation) VoiceCallIdentity(_ context.Context, host, name string) bool {
	id, ok := a.c.identityOn(host, name)
	return ok && voicecall.UsesCallAudio(id.Env)
}

func (a apiCreation) HostKnown(_ context.Context, host string) bool {
	if a.c.hosts.auth == nil {
		return false
	}
	return slices.Contains(a.c.hosts.auth.Names(), host)
}

func (a apiCreation) LatestOpus(ctx context.Context, identity *string) string {
	return admin.LatestOpus(ctx, admin.LiveModels{Lister: shareModels{c: a.c}}, identity)
}

func (a apiCreation) AdmitIdentity(host, kind string, identity *string) (func(), bool) {
	if identity == nil || strings.TrimSpace(*identity) == "" {
		return func() {}, false
	}
	return identityfence.Admit(host, kind, identity), true
}

func (a apiCreation) RequestIDInConfig(_ context.Context, requestID string) bool {
	cfg, err := a.c.hosts.cfg.Get()
	if err != nil {
		return false
	}
	for _, p := range cfg.Projects {
		for _, b := range p.Bots {
			if b.CreateRequestID != nil && *b.CreateRequestID == requestID {
				return true
			}
		}
	}
	return false
}
