package main

import (
	"context"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptsuggestion"
)

type apiSuggestWiring struct {
	store    *promptsuggestion.Store
	observer *promptsuggestion.Observer
	accept   *prompt.SuggestionAcceptor
}

func wireAPISuggest(c *core) error {
	store, slots := promptsuggestion.NewStore(), rtSlots{c}
	accept, err := prompt.NewSuggestionAcceptor(c.lcSend.send.DraftSubmit, prompt.SuggestionDeps{Store: store, Events: slots})
	if err != nil {
		return err
	}
	observer := &promptsuggestion.Observer{Store: store, DB: c.store, Reader: slots, Events: slots, Clock: c.rt.Clock, Tasks: c.rt.BgTasks}
	c.api.suggest = apiSuggestWiring{store: store, observer: observer, accept: accept}
	c.lcRun.peers.PromptSuggestion = store.PromptSuggestion
	c.events.in.Prompt = observer
	return nil
}

type apiSuggestions struct{ c *core }

var _ apicore.SuggestionAccepter = apiSuggestions{}

func (a apiSuggestions) Accept(ctx context.Context, bot, expectText string, expectRunID *string, crid string) (ports.PromptOut, error) {
	if err := (apiPrompts{a.c}).gate(ctx, bot, promptShape{}); err != nil {
		return ports.PromptOut{}, err
	}
	out, err := a.c.api.suggest.accept.Accept(ctx, bot, expectText, expectRunID, crid)
	return out, apiUpstream(err)
}
