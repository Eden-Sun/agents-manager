package main

import (
	"context"
	"os"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projecthooks"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projectrelocate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/stateview"
)

type apiWiring struct {
	hookInbox hookinbox.Inbox
}

func wireAPI(c *core) error {
	c.api = apiWiring{hookInbox: hookinbox.Inbox{DB: c.store, Clock: c.rt.Clock}}
	u := apiUnwired{}
	return apicore.Configure(apicore.Runtime{
		Store: c.store, Inbox: c.api.hookInbox, Locks: c.rt.BotLock, Emit: c.apiEmit,
		Views:     stateview.Views{Builder: stateview.Builder{Store: c.store, Sources: apiStateSources{}}, Baseline: u},
		Relocator: projectrelocate.Relocator{Store: c.store, Locks: c.rt.BotLock, LocalHome: apiLocalHome},
		Projects:  projecthooks.Hooks{Store: c.store},
		Stop:      u, Queued: u, Withdraw: u, Abandon: u, Prompt: u, Starting: u, Drafts: u, Typist: u, Draft: u, Hooks: u,
		Config: u, Hosts: u,
	})
}

func apiLocalHome() string {
	home, _ := os.UserHomeDir()
	return home
}

type apiStateSources struct{ stateview.Sources }

func (apiStateSources) Config(context.Context) (stateview.Config, error) {
	return stateview.Config{}, apiPortMissing("stateview.Sources")
}

func (apiUnwired) Baseline(context.Context) (stateview.BaselineConfig, error) {
	return stateview.BaselineConfig{}, apiPortMissing("stateview.BaselineSource")
}

func (c *core) apiEmit(kind string, payload map[string]any) {}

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
