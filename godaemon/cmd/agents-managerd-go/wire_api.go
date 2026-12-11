package main

import (
	"context"
	"log/slog"
	"os"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projecthooks"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projectrelocate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/stateview"
)

type apiWiring struct {
	hookInbox hookinbox.Inbox
	runtime   apicore.Runtime
}

func wireAPI(c *core) error {
	c.api = apiWiring{hookInbox: hookinbox.Inbox{DB: c.store, Clock: c.rt.Clock}}
	u := apiUnwired{}
	c.api.runtime = apicore.Runtime{
		Store: c.store, Inbox: c.api.hookInbox, Locks: c.rt.BotLock, Emit: c.apiEmit,
		Views:     stateview.Views{Builder: stateview.Builder{Store: c.store, Sources: apiStateSources{}}, Baseline: u},
		Relocator: projectrelocate.Relocator{Store: c.store, Locks: c.rt.BotLock, LocalHome: apiLocalHome},
		Projects:  projecthooks.Hooks{Store: c.store},
		Stop:      u, Queued: u, Withdraw: u, Abandon: u, Prompt: u, Starting: u, Drafts: u, Typist: u, Draft: u, Hooks: u,
		Config: u, Hosts: u,
	}
	return apicore.Configure(c.api.runtime)
}

func apiLocalHome() string {
	home, _ := os.UserHomeDir()
	return home
}

type apiStateSources struct{}

var _ stateview.Sources = apiStateSources{}

func (apiStateSources) Config(context.Context) (stateview.Config, error) {
	return stateview.Config{}, apiPortMissing("stateview.Sources")
}
func (apiStateSources) Connected() bool                                         { return false }
func (apiStateSources) Asleep(context.Context) map[string]stateview.SleepMarker { return nil }
func (apiStateSources) Previews(context.Context) (map[string]any, error) {
	return nil, apiPortMissing("stateview.Sources")
}
func (apiStateSources) LimitHits(context.Context, []db.Bot) map[string]quota.LimitHit { return nil }
func (apiStateSources) StaleHosts() map[string]bool                                   { return nil }
func (apiStateSources) LocalShimStale(string, bool) bool                              { return false }
func (apiStateSources) BotConnected(context.Context, db.Bot, string) bool             { return false }
func (apiStateSources) RunValue(context.Context, db.Bot, *db.Run, *cacheclock.LastTurn) (any, error) {
	return nil, apiPortMissing("stateview.Sources")
}
func (apiStateSources) PolicyRevNow(db.Bot, map[string]any, bool) (string, bool) { return "", false }
func (apiStateSources) LaunchStale(db.Bot, db.Run) bool                          { return false }
func (apiStateSources) Deferred(string) bool                                     { return false }
func (apiStateSources) LowPriority(string) any                                   { return nil }
func (apiStateSources) ClusterNames(string, []db.Bot, map[string]db.Run) map[string]string {
	return nil
}
func (apiStateSources) GitHub(context.Context, string) any { return nil }
func (apiStateSources) Top(context.Context) (stateview.Top, error) {
	return stateview.Top{}, apiPortMissing("stateview.Sources")
}

func (apiUnwired) Baseline(context.Context) (stateview.BaselineConfig, error) {
	return stateview.BaselineConfig{}, apiPortMissing("stateview.BaselineSource")
}

func (c *core) apiEmit(kind string, payload map[string]any) {
	if err := c.bus.Emit(context.Background(), kind, payload); err != nil {
		slog.Warn("api/core event was not published", "kind", kind, "error", err)
	}
}

func apiPortMissing(what string) error {
	return &ports.PortError{Kind: ports.PortUnavailable, Message: "go-p3 W7：api/core 的 " + what + " 尚未接上"}
}

type apiUnwired struct{}

func (apiUnwired) StopBot(context.Context, ports.BotID) (bool, error) {
	return false, apiPortMissing("Stopper")
}
func (apiUnwired) InterruptTurn(context.Context, ports.BotID, *ports.TurnID) error {
	return apiPortMissing("Stopper")
}
func (apiUnwired) AbortTurns(context.Context, ports.BotID, *stop.AbortTarget) (stop.AbortResult, error) {
	return stop.AbortResult{}, apiPortMissing("Stopper")
}
func (apiUnwired) SendQueuedNow(context.Context, ports.BotID, *ports.RunID) error {
	return apiPortMissing("QueuedSender")
}
func (apiUnwired) WithdrawTurn(context.Context, ports.TurnID) (start.WithdrawnPrompt, error) {
	return start.WithdrawnPrompt{}, apiPortMissing("Withdrawer")
}
func (apiUnwired) WithdrawTurnBySender(context.Context, ports.TurnID, string) error {
	return apiPortMissing("Withdrawer")
}
func (apiUnwired) AbandonTurn(context.Context, ports.TurnID) error {
	return apiPortMissing("Abandoner")
}
func (apiUnwired) PromptFromAPI(context.Context, string, string, string, []string, prompt.RelaySrc, bool, *string) (ports.PromptOut, error) {
	return ports.PromptOut{}, apiPortMissing("Prompter")
}
func (apiUnwired) PromptFromAPIQueueIfBusy(context.Context, string, string, string, []string, prompt.RelaySrc, bool, *string) (ports.PromptOut, error) {
	return ports.PromptOut{}, apiPortMissing("Prompter")
}
func (apiUnwired) PromptStartingOrQueue(context.Context, string, string, string, []string, prompt.RelaySrc, bool) (ports.PromptOut, error) {
	return ports.PromptOut{}, apiPortMissing("StartingPrompter")
}
func (apiUnwired) SubmitComposerDraft(context.Context, string, string, string) (ports.PromptOut, error) {
	return ports.PromptOut{}, apiPortMissing("DraftSubmitter")
}
func (apiUnwired) SendKeys(context.Context, string, []string, *string) error {
	return apiPortMissing("Typist")
}
func (apiUnwired) SendTextRecorded(context.Context, string, string, bool, *string, bool) (*db.Message, error) {
	return nil, apiPortMissing("Typist")
}
func (apiUnwired) ComposerDraft(context.Context, string) (map[string]any, error) {
	return nil, apiPortMissing("DraftReader")
}
func (apiUnwired) WakeInbox()                        {}
func (apiUnwired) OfferStatusline(hookrecv.HookBody) {}
func (apiUnwired) CreateProject(context.Context, apicore.NewProjectCfg) error {
	return apiPortMissing("ConfigWriter")
}
func (apiUnwired) PatchProject(context.Context, string, apicore.ProjectPatch) error {
	return apiPortMissing("ConfigWriter")
}
func (apiUnwired) RestoreProjectPath(context.Context, string, apicore.Relocation) error {
	return apiPortMissing("ConfigWriter")
}
func (apiUnwired) DeleteProject(context.Context, string, map[string]bool) error {
	return apiPortMissing("ConfigWriter")
}
func (apiUnwired) DeleteBot(context.Context, string) error              { return apiPortMissing("ConfigWriter") }
func (apiUnwired) BotEntryJSON(context.Context, string, string) *string { return nil }
func (apiUnwired) CreateBot(context.Context, string, apicore.NewBotCfg) (apicore.CreatedBot, error) {
	return apicore.CreatedBot{}, apiPortMissing("ConfigWriter")
}
func (apiUnwired) PatchBot(context.Context, string, apicore.BotPatch) error {
	return apiPortMissing("ConfigWriter")
}
func (apiUnwired) RemoteCanonicalDir(context.Context, string, string) (string, bool, error) {
	return "", false, apiPortMissing("Hosts")
}
