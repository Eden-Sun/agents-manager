package stateview

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type scopingSources struct {
	*fakeSources
	scopes   int
	unscoped int
	scoped   *scopedSources
}

type scopedSources struct {
	*fakeSources
	runValues int
}

func (s *scopingSources) ForRequest(context.Context) Sources {
	s.scopes++
	s.scoped = &scopedSources{fakeSources: s.fakeSources}
	return s.scoped
}

func (s *scopingSources) RunValue(ctx context.Context, bot db.Bot, run *db.Run, last *cacheclock.LastTurn) (any, error) {
	s.unscoped++
	return s.fakeSources.RunValue(ctx, bot, run, last)
}

func (s *scopedSources) RunValue(ctx context.Context, bot db.Bot, run *db.Run, last *cacheclock.LastTurn) (any, error) {
	s.runValues++
	return s.fakeSources.RunValue(ctx, bot, run, last)
}

func TestStateJSONAsksForOneRequestScopedSourceAndUsesItForEveryBot(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"alfa", "bravo", "charlie"} {
		e.run(e.bot("p", name))
	}
	src := &scopingSources{fakeSources: e.src}
	for round := 1; round <= 2; round++ {
		if _, err := (Builder{Store: e.store, Sources: src}).StateJSON(e.ctx); err != nil {
			t.Fatal(err)
		}
		if src.scopes != round || src.unscoped != 0 || src.scoped.runValues != 3 {
			t.Fatalf("round %d: scopes=%d unscoped run values=%d scoped run values=%d", round, src.scopes, src.unscoped, src.scoped.runValues)
		}
	}
}
