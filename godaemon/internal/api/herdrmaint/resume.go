package herdrmaint

import (
	"context"
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func postResume(ctx context.Context, rt *Runtime, r *http.Request) (any, error) {
	if err := requireService(ctx); err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	if err := refuseChildRestart(ctx, rt, id); err != nil {
		return nil, err
	}
	return detach(ctx, rt, func(bg context.Context) (any, error) {
		woke, err := rt.Wake(bg, id, wakeWhy)
		if errors.Is(err, ErrNotWired) {
			return nil, err
		}
		if err != nil {
			return nil, up(err)
		}
		if woke {
			run, err := activeRun(bg, rt, id)
			if err != nil {
				return nil, up(err)
			}
			if run == nil {
				return map[string]any{"run_id": nil, "resumed": false}, nil
			}
			return startedJSON(bg, rt, run.ID)
		}
		runID, err := rt.Start(bg, id, ports.StartOpts{ResumeNative: true, ResumeRequired: true})
		if err != nil {
			return nil, err
		}
		return startedJSON(bg, rt, runID)
	})
}

func refuseChildRestart(ctx context.Context, rt *Runtime, id string) error {
	var bot *db.Bot
	err := rt.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	if err != nil {
		return up(err)
	}
	if bot == nil || bot.ParentBotID == nil || *bot.ParentBotID == "" {
		return nil
	}
	return ports.NewLcConflict("child_restart_forbidden", map[string]any{
		"bot_id": id, "parent_bot_id": *bot.ParentBotID,
		"message": "子 agent 一律由父 bot 用 herdr 重開；被軟刪的先 POST /api/bots/{id}/restore（§10.4a）",
	})
}

func activeRun(ctx context.Context, rt *Runtime, id string) (*db.Run, error) {
	var run *db.Run
	err := rt.Store.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, id)
		return err
	})
	return run, err
}

func startedJSON(ctx context.Context, rt *Runtime, runID string) (any, error) {
	var pending, outcome, native *string
	err := rt.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, resumeOutcomeSQL, runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(db.StrictDests(&pending, &outcome, &native)...)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, up(err)
	}
	resumed, session := pending != nil, pending
	if outcome != nil {
		switch *outcome {
		case "verified":
			resumed, session = true, native
		case "mismatch":
			resumed, session = false, nil
		}
	}
	return map[string]any{"run_id": runID, "resumed": resumed, "session_id": optional(session), "resume_outcome": optional(outcome)}, nil
}

func optional(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

func detach(ctx context.Context, rt *Runtime, work func(context.Context) (any, error)) (any, error) {
	type result struct {
		out any
		err error
	}
	done := make(chan result, 1)
	rt.Spawn(resumeTask, func(bg context.Context) {
		defer close(done)
		out, err := work(bg)
		done <- result{out, err}
	})
	select {
	case res, ok := <-done:
		if !ok {
			return nil, up(errors.New("herdr upgrade resume task panicked"))
		}
		return res.out, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
