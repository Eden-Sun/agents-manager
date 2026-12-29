package main

import (
	"context"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
	"log/slog"
	"os"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projectrelocate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/stateview"
)

type apiWiring struct {
	hookInbox hookinbox.Inbox
	runtime   apicore.Runtime
	state     apiStateInputs
	relay     apiRelayWiring
	suggest   apiSuggestWiring
	recheck   apiRecheckWiring
	picks     *pickrules.Recorder
}

func wireAPI(c *core) error {
	c.api = apiWiring{hookInbox: hookinbox.Inbox{DB: c.store, Clock: c.rt.Clock}, state: c.api.state}
	wireAPIRelay(c)
	c.api.picks = c.pickRecorder()
	if err := wireAPISuggest(c); err != nil {
		return err
	}
	if err := wireAPIRecheck(c); err != nil {
		return err
	}
	state := apiStateSources{c}
	c.api.runtime = apicore.Runtime{
		Store: c.store, Tasks: c.rt.BgTasks, Inbox: c.api.hookInbox, Locks: c.rt.BotLock, Emit: c.apiEmit, Config: apiConfigWriter{c},
		Views:     stateview.Views{Builder: stateview.Builder{Store: c.store, Sources: state}, Baseline: state},
		Relocator: c.relocator(),
		Projects:  c.projects.hooks,
		Stop:      apiStops{c}, Queued: apiQueued{c}, Withdraw: apiWithdraws{c}, Abandon: apiStops{c}, TurnNow: apiPrompts{c},
		Creation: apiCreation{shareCreation: shareCreation{c: c}},
		Quotas:   apiRelayQuota{c}, Identities: apiRelayQuota{c},
		Prompt: apiPrompts{c}, Starting: apiPrompts{c}, Drafts: apiPrompts{c}, Typist: apiKeys{c}, Draft: apiDrafts{c},
		KeepWarm: apiKeepWarm{c}, Compact: apiKeys{c}, Terminal: apiTerminals{c}, Login: apiKeys{c},
		Mode: c.rt.Mode, Attach: c.attachmentFiles(),
		Port:   c.opts.port,
		Hooks:  apiHookSink{events: c.statusLineSubmitter, wake: c.wakeHookInbox},
		Agents: apiAgents{c: c}, Recheck: apiRechecks{c}, Suggest: apiSuggestions{c}, APISessions: apiSessions{c},
		PendingLocal: c.pending.local, PendingRemote: c.pending.remote, CodexAsync: c.pending.codexAsync, Jev: c.pending.jev,
		AnswerNotes: apiAnswerNotes{c}, OnCall: c.onCall,
		Policy: c.api.relay.deps.Policy, Cluster: c.api.relay.cluster, Picks: c.api.picks, Sessions: c.api.relay.deps.Sessions, Reconcile: apiRelayReconcile{c},
		Followups: c.api.relay.deps, Relay: c.api.relay.deps, Statuslines: c.lcTurn.ledger, Patching: apiPatching{c},
		APIUsage: apicore.APIUsagePorts{Config: apiUsageConfig{c}, Stuck: c.apibot.sweeper},
	}
	c.api.runtime.BotPromptPorts = c.apiBotPromptPorts()
	wireAPIDeletes(c)
	wireRewind(c)
	return apicore.Configure(c.api.runtime)
}

func (c *core) relocator() projectrelocate.Relocator {
	return projectrelocate.Relocator{Store: c.store, Locks: c.rt.BotLock, LocalHome: apiLocalHome, FleetOperators: c.fleetOperators, Remote: remoteDirProber{c}}
}

func apiLocalHome() string {
	home, _ := os.UserHomeDir()
	return home
}

func (c *core) apiEmit(kind string, payload map[string]any) {
	if err := c.bus.Emit(context.Background(), kind, payload); err != nil {
		slog.Warn("api/core event was not published", "kind", kind, "error", err)
	}
}

type apiAgents struct{ c *core }

func (a apiAgents) AgentsFresh(ctx context.Context) (ports.AgentsConfig, error) {
	if r := a.c.rt.ConfigReader; r != nil {
		return r.AgentsFresh(ctx)
	}
	return ports.AgentsConfig{}, apiPortMissing("ConfigReader")
}

func apiPortMissing(what string) error {
	return &ports.LcError{Kind: ports.LcUnavailable, Message: "go-p3 W7：api/core 的 " + what + " 尚未接上", Body: map[string]any{
		"error": "unavailable", "reason": "not_wired", "what": what, "retryable": false,
	}}
}

type statusLineSubmitter interface {
	SubmitStatusLine(hookrecv.HookBody)
}

func (c *core) statusLineSubmitter() statusLineSubmitter {
	if c.events.runtime == nil {
		return nil
	}
	return c.events.runtime
}

type apiHookSink struct {
	events func() statusLineSubmitter
	wake   func()
}

func (s apiHookSink) WakeInbox() { s.wake() }

func (s apiHookSink) OfferStatusline(body hookrecv.HookBody) {
	if sub := s.events(); sub != nil {
		sub.SubmitStatusLine(body)
		return
	}
	slog.Warn("statusline hook dropped: the events runtime is not built yet", "bot", body.BotID, "provider", body.Provider)
}
