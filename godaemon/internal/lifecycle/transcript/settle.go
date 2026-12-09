package transcript

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
)

func (e Env) SettleInFlight(ctx context.Context, bot BotRow, run RunRow, turn TurnRow) (answer, known bool) {
	if !IsTranscriptRun(bot, run) {
		return false, false
	}
	synced, err := e.Sync(ctx, run.ID)
	if err != nil || synced.Unavailable {
		return false, false
	}
	return e.settle(ctx, run, turn, synced.Pending)
}

func (e Env) settle(ctx context.Context, run RunRow, turn TurnRow, pending *string) (answer, known bool) {
	var current *string
	err := e.Store.Read(func(q db.CoreConn) error {
		t, err := db.InFlightTurn(ctx, q, run.ID)
		if err != nil || t == nil {
			return err
		}
		id := t.ID
		current = &id
		return nil
	})
	if err != nil {
		return false, false
	}
	if current == nil || *current != turn.ID {
		return true, true
	}
	sent, err := e.H.EchoTexts(ctx, turn.ID)
	if err != nil {
		return false, false
	}
	if len(sent) == 0 {
		if pending != nil {
			return false, true
		}
		applied := false
		err := e.Store.Write(ctx, func(q db.CoreConn) error {
			out, err := turnctl.SetStatusOn(ctx, q, turn.ID, "in_flight", "completed_fallback", "grok chat_history.jsonl 沒有新的一問")
			applied = out.Kind == turnctl.Applied
			return err
		})
		if err != nil {
			return false, false
		}
		if applied {
			e.H.TurnUpdated(ctx, turn.ID)
		}
		return true, true
	}
	if pending != nil {
		for _, s := range sent {
			if PromptMatches(s, *pending) {
				return false, true
			}
		}
	}
	return false, false
}
