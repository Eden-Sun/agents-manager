package runtime

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type OwnerEnv struct {
	Store  *db.CoreStore
	Events runner.Events
}

func (r *Runtime) OwnerOnJoined(ctx context.Context, env OwnerEnv, o *CompletionOwner, commit *SessionCommit) func(Completion) *Finalized {
	full := FullKey{BotID: o.Key.BotID, RunID: o.Key.RunID, TurnID: o.Key.TurnID}
	return func(joined Completion) *Finalized {
		var finalText *string
		if joined == CompletionCompleted {
			if text, ok := <-o.FinalText; ok {
				finalText = &text
			}
		}
		notes := r.TakeNotes(full)
		settled := r.Settle(ctx, o, joined, finalText, commit)
		if settled == nil {
			if !r.ShuttingDown() {
				runner.SetRunAgentStatus(ctx, env.Store, env.Events, o.Key.BotID, o.Key.RunID, "idle")
			}
			return nil
		}
		revision := settled.Committed.SessionRevision
		runner.EmitAfterCommit(ctx, env.Events, o.Key, settled.Committed)
		runner.SetRunAgentStatus(ctx, env.Store, env.Events, o.Key.BotID, o.Key.RunID, "idle")
		if notes.Compaction != nil {
			runner.PostCompactionNotice(ctx, env.Store, env.Events, o.Key, *notes.Compaction)
		}
		if notes.ModelSwitch != nil {
			runner.PostModelSwitchNotice(ctx, env.Store, env.Events, o.Key, *notes.ModelSwitch)
		}
		switch {
		case joined == CompletionFailed:
			reason := "unknown"
			if notes.FailReason != nil {
				reason = *notes.FailReason
			}
			runner.PostFailureNotice(ctx, env.Store, env.Events, o.Key, reason)
		case notes.CapReached != nil:
			runner.PostCapNotice(ctx, env.Store, env.Events, o.Key, *notes.CapReached)
		case notes.TimeLimited != nil:
			runner.PostTimeLimitNotice(ctx, env.Store, env.Events, o.Key, *notes.TimeLimited)
		}
		outcome := settled.Payload.Outcome()
		clean := (joined == CompletionCompleted && outcome == core.JoinCompleted) || (joined == CompletionFailed && outcome == core.JoinFailed)
		if clean && settled.Published {
			r.race("api_same_run_owner_before_exit", o.Key.RunID)
			if r.ShuttingDown() {
				return nil
			}
			return &Finalized{Identity: o.Identity, Revision: revision, Payload: settled.Payload}
		}
		return nil
	}
}

func (r *Runtime) PublishOnlyOnJoined(ctx context.Context, store *db.CoreStore, commit SessionCommit, before func()) func(Completion) *Finalized {
	return func(Completion) *Finalized {
		if before != nil {
			before()
		}
		if r.ShuttingDown() {
			return nil
		}
		revision, ok, err := runner.StoredRevision(ctx, store, commit.Identity)
		if err != nil || !ok {
			slog.Warn("session revision lookup failed after join", "error_code", completionStorageError)
			return nil
		}
		commit.publish(revision)
		return nil
	}
}
