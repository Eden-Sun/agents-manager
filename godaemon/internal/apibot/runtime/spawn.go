package runtime

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

func (r *Runtime) Spawn(ctx context.Context, p SpawnPorts, key FullKey) error {
	return r.spawn(ctx, p, key, false)
}

func (r *Runtime) SpawnNative(ctx context.Context, p SpawnPorts, key FullKey) error {
	if !r.Ready() {
		return stop.APIUpstream
	}
	return r.spawn(ctx, p, key, true)
}

var ErrSpawnReverted = errors.New("api spawn reverted")

type onceFunc struct {
	once sync.Once
	fn   func()
}

func (o *onceFunc) Do() { o.once.Do(o.fn) }

func (r *Runtime) spawn(ctx context.Context, p SpawnPorts, key FullKey, native bool) error {
	merged, cancelMerged := r.withShutdown(ctx)
	defer cancelMerged()
	r.awaitSameRunHandover(merged, key)
	rk := RunKey{BotID: key.BotID, RunID: key.RunID}
	release, err := r.bothGates(merged, rk)
	if err != nil {
		return stop.APIUnconfirmed
	}
	gates := &onceFunc{fn: release}
	defer gates.Do()
	r.mu.Lock()
	_, quarantined := r.quarantine[key.BotID]
	r.mu.Unlock()
	if quarantined {
		return stop.APIUnconfirmed
	}
	if !native {
		r.cleanupTerminalControls(ctx)
	}
	prior, err := r.PriorFor(key)
	if err != nil {
		return err
	}
	if prior != nil {
		proof := prior.Proof
		id := proof.Identity
		if id.BotID != prior.Key.BotID || id.RunID != prior.Key.RunID || id.TurnID != prior.Key.TurnID || r.registry.IsActive(key.RunID) {
			return stop.APIBusy
		}
		if !p.VerifyProof(ctx, proof) {
			return stop.APIBusy
		}
		r.mu.Lock()
		cur, ok := r.sessions[key.BotID]
		r.mu.Unlock()
		if !ok || cur.Identity != id || cur.Revision != proof.Revision {
			return stop.APIBusy
		}
	}
	plan, err := p.Plan(ctx, key, native)
	if err != nil {
		return err
	}
	handed := false
	defer func() {
		if !handed {
			CloseTools(plan.Tools)
		}
	}()
	if prior != nil {
		same, err := p.SameConversation(ctx, prior.Proof.Identity.TurnID, key, native)
		if err != nil || !same {
			return stop.APIBusy
		}
	}
	if native {
		if _, err := plan.NewProvider(); err != nil {
			return p.FailPendingTurn(ctx, key, err)
		}
	}
	identity, expected, oldGate, err := r.identityForTurn(ctx, p, key)
	if err != nil {
		return err
	}
	busyOr := func(other error) error {
		if prior != nil {
			return stop.APIBusy
		}
		return other
	}
	provider, err := plan.NewProvider()
	var adapter *runner.Adapter
	var state core.State
	var prev *db.Fence
	var prevCheckpoint string
	revert := func() {
		back := context.WithoutCancel(ctx)
		cur := db.Fence{Session: identity.SessionID, Bot: identity.BotID, Run: identity.RunID, Turn: identity.TurnID, Generation: identity.Generation}
		ok, err := db.APIBotRevertOwner(back, r.store, cur, prev, prevCheckpoint)
		if err != nil || !ok {
			if adapter != nil {
				slog.Warn("API bot session not restored after a failed spawn", "bot", key.BotID, "run", key.RunID, "turn", key.TurnID, "matched", ok, "storage_error", err != nil)
			}
			return
		}
		_ = p.FailPendingTurn(back, key, ErrSpawnReverted)
	}
	if expected != nil {
		if err == nil {
			old := expected.Identity
			f := db.Fence{Session: old.SessionID, Bot: old.BotID, Run: old.RunID, Turn: old.TurnID, Generation: old.Generation, Revision: expected.Revision}
			if prevCheckpoint, err = db.APIBotCheckpointRaw(ctx, r.store, f); err == nil {
				prev = &f
			}
		}
		if err == nil {
			adapter, state, err = runner.Rebind(ctx, r.store, p.Clock(), expected.Identity, expected.Revision, identity, provider, plan.SystemText, plan.Limits, plan.HTTP, plan.Tools)
		}
		if err != nil {
			if prev != nil {
				revert()
			}
			if oldGate != nil {
				r.mu.Lock()
				if cur, ok := r.sessions[key.BotID]; ok && cur == *expected {
					delete(r.sessions, key.BotID)
				}
				r.mu.Unlock()
				oldGate()
			}
			return busyOr(stop.APIUnconfirmed)
		}
	} else {
		if err != nil {
			return stop.APIUpstream
		}
		adapter, err = runner.New(ctx, r.store, p.Clock(), identity, provider, plan.SystemText, plan.Limits, plan.HTTP, plan.Tools)
		if err != nil {
			return stop.APIUpstream
		}
		system := plan.SystemText
		state = core.State{System: &system}
	}
	adapter = adapter.WithProgressSink(p.Progress())
	if oldGate != nil {
		oldGate()
	}
	if state.APIPending || state.ToolPending != nil {
		revert()
		return busyOr(stop.APIUnconfirmed)
	}
	var modelSwitch *string
	if expected != nil && len(state.Responses) > 0 {
		if prev := state.Responses[len(state.Responses)-1].Model; prev != plan.Model {
			note := "已從 " + prev + " 換成 " + plan.Model + "，之前的推理區塊可能不會帶入"
			modelSwitch = &note
		}
	}
	needsUpdate := state.System != nil && *state.System != plan.SystemText && !alreadyUpdatedWith(state.Messages, plan.SystemText)
	if plan.OpenAI && len(plan.Attachments) > 0 {
		slog.Warn("openai-api turn carries attachments; refused (attachments_unsupported_for_kind)", "bot", key.BotID, "turn", key.TurnID)
		revert()
		return stop.APIUpstream
	}
	state.Messages = append(state.Messages, core.Message{Role: "user", Content: userContent(plan, needsUpdate)})
	if err := adapter.Save(ctx, &state); err != nil {
		revert()
		return busyOr(stop.APIUpstream)
	}
	r.race("api_run_spawn_after_owner_writes", key.RunID)
	return r.install(ctx, p, key, native, prior, plan, identity, expected, adapter, state, modelSwitch, gates, &handed, revert)
}

func (r *Runtime) identityForTurn(ctx context.Context, p SpawnPorts, key FullKey) (core.AdapterIdentity, *SessionCursor, func(), error) {
	r.mu.Lock()
	cur, has := r.sessions[key.BotID]
	r.mu.Unlock()
	if has {
		generation := cur.Identity.Generation
		if cur.Identity.RunID != key.RunID {
			if generation == math.MaxInt64 {
				return core.AdapterIdentity{}, nil, nil, stop.APIUnconfirmed
			}
			generation++
		}
		c := cur
		return core.AdapterIdentity{SessionID: cur.Identity.SessionID, BotID: key.BotID, RunID: key.RunID, TurnID: key.TurnID, Generation: generation}, &c, nil, nil
	}
	old, exists, err := p.ExistingSessionOwner(ctx, key.BotID)
	if err != nil {
		if exists {
			return core.AdapterIdentity{}, nil, nil, stop.APIUnconfirmed
		}
		return core.AdapterIdentity{}, nil, nil, stop.APIUpstream
	}
	if !exists {
		return core.AdapterIdentity{SessionID: db.NewULID(), BotID: key.BotID, RunID: key.RunID, TurnID: key.TurnID, Generation: 1}, nil, nil, nil
	}
	if !r.Ready() || r.ShuttingDown() || old == "" || old == key.RunID {
		return core.AdapterIdentity{}, nil, nil, stop.APIUnconfirmed
	}
	merged, cancel := r.withShutdown(ctx)
	defer cancel()
	oldRelease, err := r.runs.lock(merged, RunKey{BotID: key.BotID, RunID: old})
	if err != nil {
		return core.AdapterIdentity{}, nil, nil, stop.APIUnconfirmed
	}
	fail := func(e error) (core.AdapterIdentity, *SessionCursor, func(), error) {
		oldRelease()
		return core.AdapterIdentity{}, nil, nil, e
	}
	r.mu.Lock()
	busy := r.registry.IsActive(old) || r.registry.IsActive(key.RunID)
	if !busy {
		for k, rec := range r.controls {
			if k.BotID == key.BotID && (!rec.ownerExited || !rec.joined.get().JoinedOK() || r.registry.IsActive(k.RunID)) {
				busy = true
				break
			}
		}
	}
	r.mu.Unlock()
	if busy {
		return fail(stop.APIBusy)
	}
	proven, err := p.ProveNativeResume(ctx, key.BotID, key.RunID, old)
	if err != nil {
		slog.Info("API session continuity unconfirmed", "reason", "api_native_resume_unconfirmed")
		return fail(err)
	}
	if r.ShuttingDown() || proven.Identity.Generation == math.MaxInt64 {
		return fail(stop.APIUnconfirmed)
	}
	r.mu.Lock()
	if _, taken := r.sessions[key.BotID]; taken {
		r.mu.Unlock()
		return fail(stop.APIUnconfirmed)
	}
	r.sessions[key.BotID] = proven
	r.mu.Unlock()
	c := proven
	return core.AdapterIdentity{SessionID: proven.Identity.SessionID, BotID: key.BotID, RunID: key.RunID, TurnID: key.TurnID, Generation: proven.Identity.Generation + 1}, &c, oldRelease, nil
}

func (r *Runtime) install(ctx context.Context, p SpawnPorts, key FullKey, native bool, prior *PriorRef, plan TurnPlan, identity core.AdapterIdentity, expected *SessionCursor, adapter *runner.Adapter, state core.State, modelSwitch *string, gates *onceFunc, handed *bool, revert func()) error {
	finalText := make(chan string, 1)
	var releaseCh, acceptCh chan bool
	if native {
		releaseCh, acceptCh = make(chan bool, 1), make(chan bool, 1)
	}
	tools := timedTools{inner: plan.Tools, store: r.store, botID: key.BotID, turnID: key.TurnID}
	task := r.turnTask(key, plan, adapter, state, tools, modelSwitch, finalText, releaseCh)
	turnKey := runner.TurnKey{BotID: key.BotID, RunID: key.RunID, TurnID: key.TurnID}
	owner := &CompletionOwner{Store: DBCompletionStore{DB: r.store}, Key: turnKey, Identity: identity, FinalText: finalText}
	commit := &SessionCommit{Runtime: r, BotID: key.BotID, Identity: identity, Expected: expected}
	inner := r.OwnerOnJoined(r.shutdown, OwnerEnv{Store: r.store, Events: p.Events()}, owner, commit)
	onJoined := inner
	if native {
		onJoined = func(c Completion) *Finalized {
			if !<-acceptCh {
				return nil
			}
			return inner(c)
		}
	}
	r.race("api_same_run_before_control_cas", key.RunID)
	inst, err := r.Install(RunSpec{Key: key, Prior: prior, Task: task, OnJoined: onJoined})
	if err != nil {
		revert()
		return stop.APIBusy
	}
	*handed = true
	runner.SetRunAgentStatus(ctx, r.store, p.Events(), key.BotID, key.RunID, "working")
	if !native {
		r.race("api_run_spawn_after_registry", key.RunID)
		return nil
	}
	abort := func() error {
		acceptCh <- false
		inst.Cancel()
		close(releaseCh)
		gates.Do()
		wait, cancel := context.WithTimeout(context.Background(), ShutdownJoinTimeout)
		defer cancel()
		_, _ = inst.Wait(wait)
		return stop.APIUnconfirmed
	}
	r.race("api_native_before_delivery_commit", key.TurnID)
	if err := p.AdmitNativeDelivery(ctx, key); err != nil {
		return abort()
	}
	r.race("api_native_after_delivery_commit", key.TurnID)
	if r.ShuttingDown() {
		return abort()
	}
	acceptCh <- true
	releaseCh <- true
	r.race("api_run_spawn_after_registry", key.RunID)
	return nil
}

func (r *Runtime) turnTask(key FullKey, plan TurnPlan, adapter *runner.Adapter, state core.State, tools runner.Tools, modelSwitch *string, finalText chan<- string, release <-chan bool) func(context.Context) (core.TurnOutcome, error) {
	return func(ctx context.Context) (core.TurnOutcome, error) {
		defer CloseTools(plan.Tools)
		defer close(finalText)
		if release != nil {
			select {
			case <-r.shutdown.Done():
				return core.TurnCancelled(), nil
			case <-ctx.Done():
				return core.TurnCancelled(), nil
			case ok := <-release:
				if !ok {
					return core.TurnCancelled(), nil
				}
			}
		}
		r.race("api_run_runner_before_entry", key.RunID)
		before := len(state.Responses)
		soft, hard := TurnDeadlines(plan.TurnTimeoutSecs)
		started := time.Now()
		softAt := started.Add(soft)
		slog.Info("API bot turn started", "bot", key.BotID, "run", key.RunID, "turn", key.TurnID, "max_calls", plan.MaxCalls, "turn_timeout_secs", plan.TurnTimeoutSecs, "soft_limit_secs", int64(soft/time.Second), "hard_limit_secs", int64(hard/time.Second))
		var softLogged sync.Once
		wrapUp := func() bool {
			reached := !time.Now().Before(softAt)
			if reached {
				softLogged.Do(func() {
					slog.Warn("API bot turn reached its soft time limit; wrapping up", "bot", key.BotID, "turn", key.TurnID)
				})
			}
			return reached
		}
		interrupted := func() bool { return r.UserInterrupted(key) }
		runCtx, cancelRun := context.WithCancel(ctx)
		defer cancelRun()
		res := AwaitRunnerDeadline(func() (runner.Halt, error) {
			return runner.RunWithWrapUp(runCtx, adapter.Codec(), adapter, tools, adapter, &state, plan.MaxCalls, interrupted, wrapUp)
		}, cancelRun, hard)
		refusalText, refused := adapter.TakeRefusal()
		var refusal *string
		if refused {
			refusal = &refusalText
		}
		slog.Info("API bot turn finished", "bot", key.BotID, "run", key.RunID, "turn", key.TurnID, "elapsed_secs", int64(time.Since(started)/time.Second), "calls", len(state.Responses)-before, "deadline_elapsed", res.DeadlineElapsed, "halt", haltLabel(res))
		for i := len(state.Responses) - 1; i >= before; i-- {
			resp := state.Responses[i]
			has := false
			for _, b := range resp.Content {
				if m, ok := b.(map[string]any); ok && m["type"] == "compaction" {
					has = true
				}
			}
			if note, ok := runner.CompactionNote(resp.Usage, has); ok {
				r.RecordCompactionNote(key, note)
				break
			}
		}
		if modelSwitch != nil {
			r.RecordModelSwitchNote(key, *modelSwitch)
		}
		var outcome core.TurnOutcome
		if res.DeadlineElapsed {
			outcome = core.TurnFailed("turn_timeout:" + itoa64(plan.TurnTimeoutSecs))
		} else {
			if reason := LimitStopReason(res.Halt, res.Err); reason != "" {
				r.storeStopReason(key, reason)
			}
			if res.Err == nil && res.Halt.Kind == runner.HaltTimeLimit {
				r.RecordTimeLimited(key, plan.TurnTimeoutSecs)
			}
			if res.Err == nil && res.Halt.Kind == runner.HaltMaxCallsReached {
				r.RecordCapReached(key, plan.MaxCalls)
			}
			outcome = MapRunnerResult(res.Halt, res.Err, ctx.Err() != nil, refusal)
			if outcome.IsCancelled() && r.ClearUserInterrupt(key) {
				outcome = core.TurnFailed("user_interrupted")
			}
		}
		r.ClearUserInterrupt(key)
		if outcome.IsFailed() {
			r.RecordFailReason(key, outcome.FailureReason())
		}
		if outcome.IsCompleted() {
			codec := adapter.Codec()
			var pick *core.Response
			for i := len(state.Responses) - 1; i >= 0; i-- {
				if text := runner.FinalText(codec, state.Responses[i]); trimmedNonEmpty(text) {
					pick = &state.Responses[i]
					break
				}
			}
			if pick == nil && len(state.Responses) > 0 {
				pick = &state.Responses[len(state.Responses)-1]
			}
			if pick != nil {
				finalText <- runner.FinalText(codec, *pick)
			}
		}
		return outcome, nil
	}
}

func (r *Runtime) storeStopReason(key FullKey, reason string) {
	err := r.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), "UPDATE turns SET stop_reason = ? WHERE id = ? AND run_id = ?", reason, key.TurnID, key.RunID)
		return err
	})
	if err != nil {
		slog.Warn("API bot turn stop reason could not be stored", "bot", key.BotID, "turn", key.TurnID, "error_code", completionStorageError)
	}
}

func haltLabel(res RunnerOutcome) string {
	var re *runner.RunError
	if errors.As(res.Err, &re) {
		if re.Kind == runner.ErrModel {
			var ae *core.APIError
			if errors.As(re.Model, &ae) {
				return "Model(" + core.APIErrorReason(*ae) + ")"
			}
			return "Model"
		}
		return re.Error()
	}
	if res.Err != nil {
		return "Error"
	}
	return "Ok"
}
