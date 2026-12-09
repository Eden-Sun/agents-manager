package runtime

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	CompletionMaxAttempts  = 3
	CompletionBaseDelay    = 25 * time.Millisecond
	completionStorageError = "api_completion_storage"
)

type CompletionStore interface {
	Store(ctx context.Context, key runner.TurnKey, id core.AdapterIdentity, payload core.Payload) (runner.Outcome, error)
	Probe(ctx context.Context, id core.AdapterIdentity, payload core.Payload) (runner.Probe, error)
	OwnerIsCurrent(ctx context.Context, key runner.TurnKey, id core.AdapterIdentity) (bool, error)
	Load(ctx context.Context, id core.AdapterIdentity) (*core.Stored, error)
	FenceStale(ctx context.Context, item core.Pending) error
}

type DBCompletionStore struct{ DB *db.CoreStore }

func (s DBCompletionStore) Store(ctx context.Context, key runner.TurnKey, id core.AdapterIdentity, payload core.Payload) (runner.Outcome, error) {
	return runner.StoreDurableAfterJoin(ctx, s.DB, key, id, payload)
}

func (s DBCompletionStore) Probe(ctx context.Context, id core.AdapterIdentity, payload core.Payload) (runner.Probe, error) {
	return runner.ProbeAfterJoin(ctx, s.DB, id, payload)
}

func (s DBCompletionStore) OwnerIsCurrent(ctx context.Context, key runner.TurnKey, id core.AdapterIdentity) (bool, error) {
	return runner.CompletionOwnerIsCurrent(ctx, s.DB, key, id)
}

func (s DBCompletionStore) Load(ctx context.Context, id core.AdapterIdentity) (*core.Stored, error) {
	return core.Load(ctx, s.DB, id)
}

func (s DBCompletionStore) FenceStale(ctx context.Context, item core.Pending) error {
	return core.FenceStale(ctx, s.DB, item)
}

type SettleHooks struct {
	BeforeStorage         func(ctx context.Context)
	RetryObserved         func(failures int)
	Delay                 func(failures int) time.Duration
	AfterCommitPrePublish func(ctx context.Context)
}

type SessionCommit struct {
	Runtime  *Runtime
	BotID    string
	Identity core.AdapterIdentity
	Expected *SessionCursor
}

func (c SessionCommit) publish(revision int64) bool {
	return c.Runtime.PublishSessionCursor(c.Expected, c.Identity, revision)
}

type CompletionOwner struct {
	Store     CompletionStore
	Key       runner.TurnKey
	Identity  core.AdapterIdentity
	FinalText <-chan string
	Hooks     SettleHooks
}

type recoveryReason string

const (
	reasonShortRetry    recoveryReason = "api_completion_short_retry"
	reasonBackoff       recoveryReason = "api_completion_backoff"
	reasonAwaitingProof recoveryReason = "api_completion_awaiting_proof"
	reasonRecovered     recoveryReason = "api_completion_recovered"
	reasonShutdown      recoveryReason = "api_completion_shutdown"
	reasonFenced        recoveryReason = "api_completion_fenced"
	reasonOwnerEnded    recoveryReason = "api_completion_owner_ended"
)

func logRecovery(key runner.TurnKey, reason recoveryReason, failures int) {
	slog.Info("API bot joined-completion recovery", "bot", key.BotID, "run", key.RunID, "turn", key.TurnID, "reason", string(reason), "failures", failures)
}

func warnStorage(key runner.TurnKey) {
	slog.Warn("joined API-bot completion storage requires recovery", "bot", key.BotID, "run", key.RunID, "turn", key.TurnID, "error_code", completionStorageError)
}

func RetryDelayFor(failures int) time.Duration {
	if failures < CompletionMaxAttempts {
		return CompletionBaseDelay
	}
	shift := min(failures-CompletionMaxAttempts, 5)
	return min(time.Duration(1<<shift)*time.Second, 30*time.Second)
}

type Settled struct {
	Committed runner.Committed
	Payload   core.Payload
	Published bool
}

func (o *CompletionOwner) retireStale(ctx context.Context) bool {
	current, err := o.Store.OwnerIsCurrent(ctx, o.Key, o.Identity)
	if err != nil || current {
		return false
	}
	stored, err := o.Store.Load(ctx, o.Identity)
	if err == nil && stored != nil && stored.State == core.ReceiptPending {
		if o.Store.FenceStale(ctx, stored.Item) != nil {
			warnStorage(o.Key)
		}
	}
	return true
}

func (r *Runtime) Settle(ctx context.Context, o *CompletionOwner, joined Completion, finalText *string, commit *SessionCommit) *Settled {
	var payload core.Payload
	var err error
	if joined == CompletionCompleted && finalText != nil {
		payload, err = core.VisiblePayload(*finalText)
	} else {
		payload, err = core.EndedPayload(core.JoinFailed)
	}
	if err != nil {
		warnStorage(o.Key)
		return nil
	}
	delay := o.Hooks.Delay
	if delay == nil {
		delay = RetryDelayFor
	}
	failures := 0
	needsProof := false
	var last recoveryReason
	down := func() bool { return ctx.Err() != nil || r.ShuttingDown() }
	for {
		if down() {
			logRecovery(o.Key, reasonShutdown, failures)
			return nil
		}
		var release func()
		if commit != nil {
			merged, cancel := r.withShutdown(ctx)
			release, err = r.runs.lock(merged, RunKey{BotID: commit.BotID, RunID: commit.Identity.RunID})
			cancel()
			if err != nil {
				logRecovery(o.Key, reasonShutdown, failures)
				return nil
			}
		}
		if failures == 0 && o.Hooks.BeforeStorage != nil {
			o.Hooks.BeforeStorage(ctx)
			if down() {
				if release != nil {
					release()
				}
				return nil
			}
		}
		var committed *runner.Committed
		var stored runner.Outcome
		var storeErr error
		if needsProof {
			storeErr = runner.ErrAmbiguous
		} else {
			stored, storeErr = o.Store.Store(ctx, o.Key, o.Identity, payload)
		}
		switch {
		case storeErr == nil && stored.Fenced:
			logRecovery(o.Key, reasonFenced, failures)
			if release != nil {
				release()
			}
			return nil
		case storeErr == nil:
			committed = stored.Committed
		case errors.Is(storeErr, runner.ErrRetryable):
			if o.retireStale(ctx) {
				logRecovery(o.Key, reasonOwnerEnded, failures)
				if release != nil {
					release()
				}
				return nil
			}
		default:
			probe, perr := o.Store.Probe(ctx, o.Identity, payload)
			switch {
			case perr == nil && probe.Kind == runner.ProbeApplied:
				committed = probe.Committed
			case perr == nil && probe.Kind == runner.ProbePending:
				needsProof = false
			case perr == nil && probe.Kind == runner.ProbeStale:
				if probe.Stale != nil && o.Store.FenceStale(ctx, *probe.Stale) != nil {
					warnStorage(o.Key)
				}
				logRecovery(o.Key, reasonFenced, failures)
				if release != nil {
					release()
				}
				return nil
			default:
				needsProof = true
				if o.retireStale(ctx) {
					logRecovery(o.Key, reasonOwnerEnded, failures)
					if release != nil {
						release()
					}
					return nil
				}
			}
		}
		if committed != nil {
			if o.Hooks.AfterCommitPrePublish != nil {
				o.Hooks.AfterCommitPrePublish(ctx)
			}
			if down() {
				if release != nil {
					release()
				}
				logRecovery(o.Key, reasonShutdown, failures)
				return nil
			}
			published := commit != nil && commit.publish(committed.SessionRevision)
			if release != nil {
				release()
			}
			if failures != 0 {
				logRecovery(o.Key, reasonRecovered, failures)
			}
			return &Settled{Committed: *committed, Payload: payload, Published: published}
		}
		if release != nil {
			release()
		}
		failures++
		reason := reasonShortRetry
		switch {
		case needsProof:
			reason = reasonAwaitingProof
		case failures >= CompletionMaxAttempts:
			reason = reasonBackoff
		}
		if last != reason {
			logRecovery(o.Key, reason, failures)
			last = reason
		}
		if o.Hooks.RetryObserved != nil {
			o.Hooks.RetryObserved(failures)
		}
		timer := time.NewTimer(delay(failures))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			logRecovery(o.Key, reasonShutdown, failures)
			return nil
		case <-r.shutdown.Done():
			timer.Stop()
			logRecovery(o.Key, reasonShutdown, failures)
			return nil
		}
	}
}
