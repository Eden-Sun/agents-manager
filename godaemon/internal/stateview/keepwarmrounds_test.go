package stateview

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type anchoredSources struct{ *fakeSources }

func (anchoredSources) RunValue(_ context.Context, _ db.Bot, run *db.Run, last *cacheclock.LastTurn) (any, error) {
	if run == nil {
		return nil, nil
	}
	view := map[string]any{"id": run.ID, "last_api_at": nil}
	if last != nil && last.CompletedAt != nil {
		view["last_api_at"] = *last.CompletedAt
	}
	return view, nil
}

func TestStateAndBotChangedCarryTheRemainingKeepWarmRounds(t *testing.T) {
	e := newEnv(t)
	id := e.bot("p", "alfa")
	e.run(id)
	e.exec("UPDATE bots SET managed_by = 'child', runtime_override_json = '{\"keep_warm_rounds\":2}' WHERE id = ?", id)
	e.exec("INSERT INTO conversations (id,bot_id,created_at) VALUES ('c',?,'2026-09-15T00:00:00.000Z')", id)
	turn := func(turnID string, crid any, at string) {
		e.exec("INSERT INTO turns (id,conversation_id,origin,status,client_request_id,created_at,completed_at) VALUES (?,'c','web','completed',?,?,?)", turnID, crid, at, at)
	}
	want := func(max, left any) {
		t.Helper()
		builder := Builder{Store: e.store, Sources: anchoredSources{e.src}}
		state, err := builder.StateJSON(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		full := botByID(t, state, id)
		payload, ok := builder.BotChangedPayload(e.ctx, id)
		if !ok {
			t.Fatal("no bot_changed payload")
		}
		patch := payload["patch"].(map[string]any)
		for _, got := range []map[string]any{full, patch} {
			if got["keep_warm_rounds_max"] != max || got["keep_warm_rounds_left"] != left {
				t.Fatal(got["keep_warm_rounds_max"], got["keep_warm_rounds_left"], "want", max, left)
			}
		}
	}
	want(int64(2), int64(2))
	turn("real", nil, "2026-09-15T01:00:00.000Z")
	turn("k1", "keep-warm:a", "2026-09-15T02:00:00.000Z")
	want(int64(2), int64(1))
	turn("k2", "keep-warm:a:1", "2026-09-15T03:00:00.000Z")
	turn("k3", "keep-warm:a:2", "2026-09-15T04:00:00.000Z")
	want(int64(2), int64(0))
	turn("real2", nil, "2026-09-15T05:00:00.000Z")
	want(int64(2), int64(2))
	e.exec("UPDATE projects SET mode = 'expert' WHERE id = 'p'")
	want(nil, nil)
}
