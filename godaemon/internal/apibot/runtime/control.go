package runtime

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

type StopEvidence struct {
	NoLiveRunner bool
	TurnID       string
	Completion   Completion
}

type StopProof struct {
	Key      RunKey
	Evidence StopEvidence
}

func (r *Runtime) StopProof(ctx context.Context, key RunKey) (StopProof, error) {
	if !r.Ready() {
		return StopProof{}, stop.APIUpstream
	}
	r.race("api_run_stop_before_admission", key.RunID)
	release, err := r.bothGates(ctx, key)
	if err != nil {
		return StopProof{}, stop.APIUnconfirmed
	}
	defer release()
	var botID, state string
	found := false
	err = r.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT bot_id,state FROM runs WHERE id=?", key.RunID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(db.StrictDests(&botID, &state)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		return StopProof{}, stop.APIUpstream
	}
	if !found || botID != key.BotID || state != "stopping" {
		return StopProof{}, stop.APIIdentityMismatch
	}
	inFlight, err := scalarExists(ctx, r.store, "SELECT EXISTS(SELECT 1 FROM turns WHERE run_id=? AND status='in_flight')", key.RunID)
	if err != nil {
		return StopProof{}, stop.APIUpstream
	}
	if inFlight {
		return StopProof{}, stop.APIBusy
	}
	type joined struct {
		join core.RunStopJoin
		err  error
	}
	done := make(chan joined, 1)
	go func() {
		defer gosafe.Recover("runtime.Runtime.StopProof")
		j, err := r.registry.StopAndJoinRun(key.RunID)
		done <- joined{j, err}
	}()
	timer := time.NewTimer(r.joinTimeout)
	defer timer.Stop()
	var res joined
	select {
	case res = <-done:
	case <-timer.C:
		return StopProof{}, stop.APIUnconfirmed
	}
	if res.err != nil {
		var re core.RegistryError
		if errors.As(res.err, &re) && re.IsIdentityMismatch() {
			return StopProof{}, stop.APIIdentityMismatch
		}
		return StopProof{}, stop.APIUnconfirmed
	}
	if res.join.NoLiveRunner() {
		return StopProof{Key: key, Evidence: StopEvidence{NoLiveRunner: true}}, nil
	}
	return StopProof{Key: key, Evidence: StopEvidence{TurnID: res.join.TurnID(), Completion: completionOf(res.join.Outcome())}}, nil
}

func (r *Runtime) waitJoin(ctx context.Context, cell *joinCell) (JoinState, error) {
	for {
		state, changed := cell.snapshot()
		switch {
		case state.Joined():
			return state, nil
		case state.TimedOut():
			return state, stop.APIUnconfirmed
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return state, stop.APIUnconfirmed
		}
	}
}

func completionResult(state JoinState) (Completion, error) {
	switch state.err {
	case JoinUnconfirmed:
		return 0, stop.APIUnconfirmed
	case JoinIdentityMismatch:
		return 0, stop.APIIdentityMismatch
	}
	return state.completion, nil
}

func (r *Runtime) CancelAndJoin(ctx context.Context, key FullKey) (Completion, error) {
	if !r.Ready() {
		return 0, stop.APIUpstream
	}
	release, err := r.bothGates(ctx, RunKey{key.BotID, key.RunID})
	if err != nil {
		return 0, stop.APIUnconfirmed
	}
	var cancel func()
	var cell *joinCell
	r.mu.Lock()
	rec, ok := r.controls[key]
	if !ok {
		other := false
		for k := range r.controls {
			if k.BotID == key.BotID && k.RunID == key.RunID {
				other = true
			}
		}
		r.mu.Unlock()
		release()
		if other {
			return 0, stop.APIBusy
		}
		return 0, stop.APIUnconfirmed
	}
	cancel, cell = rec.cancel, rec.joined
	r.mu.Unlock()
	stopping, err := scalarExists(ctx, r.store, "SELECT EXISTS(SELECT 1 FROM runs r JOIN turns t ON t.run_id=r.id WHERE r.id=? AND r.bot_id=? AND t.id=? AND r.state='stopping' AND t.status='in_flight')", key.RunID, key.BotID, key.TurnID)
	if err != nil {
		release()
		return 0, stop.APIUpstream
	}
	if !stopping {
		release()
		return 0, stop.APIIdentityMismatch
	}
	release()
	cancel()
	state, err := r.waitJoin(ctx, cell)
	if err != nil {
		return 0, err
	}
	return completionResult(state)
}

func (r *Runtime) InterruptTurn(ctx context.Context, key FullKey) (Completion, error) {
	release, err := r.bothGates(ctx, RunKey{key.BotID, key.RunID})
	if err != nil {
		return 0, stop.APIUnconfirmed
	}
	r.mu.Lock()
	rec, ok := r.controls[key]
	if !ok {
		r.mu.Unlock()
		release()
		return 0, stop.APIIdentityMismatch
	}
	cancel, cell := rec.cancel, rec.joined
	r.mu.Unlock()
	live, err := scalarExists(ctx, r.store, "SELECT EXISTS(SELECT 1 FROM runs r JOIN turns t ON t.run_id=r.id WHERE r.id=? AND r.bot_id=? AND t.id=? AND r.state='running' AND t.status='in_flight')", key.RunID, key.BotID, key.TurnID)
	if err != nil {
		release()
		return 0, stop.APIUpstream
	}
	if !live || !cell.get().Pending() {
		release()
		return 0, stop.APIIdentityMismatch
	}
	r.setInterrupt(key, true)
	release()
	cancel()
	state, err := r.waitJoin(ctx, cell)
	if err != nil {
		return 0, err
	}
	completion, err := completionResult(state)
	if err != nil {
		return 0, err
	}
	r.setInterrupt(key, false)
	deadline := time.Now().Add(10 * time.Second)
	for {
		var status string
		found := false
		err := r.store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, "SELECT status FROM turns WHERE id=? AND run_id=?", key.TurnID, key.RunID)
			if err != nil {
				return err
			}
			defer rows.Close()
			if rows.Next() {
				found = true
				return rows.Scan(db.StrictDests(&status)...)
			}
			return rows.Err()
		})
		if err != nil {
			return 0, stop.APIUpstream
		}
		if found && status != "in_flight" {
			return completion, nil
		}
		if time.Now().After(deadline) {
			return 0, stop.APIUnconfirmed
		}
		select {
		case <-ctx.Done():
			return 0, stop.APIUnconfirmed
		case <-time.After(20 * time.Millisecond):
		}
	}
}

type PriorRef struct {
	Key      FullKey
	identity *tag
	Proof    *Finalized
}

func (r *Runtime) PriorFor(key FullKey) (*PriorRef, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []FullKey
	for k := range r.controls {
		if k.BotID == key.BotID && k.RunID == key.RunID {
			found = append(found, k)
		}
	}
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
	default:
		return nil, stop.APIBusy
	}
	old := found[0]
	rec := r.controls[old]
	if !rec.joined.get().CompletedOrFailed() {
		slog.Info("API bot same-run admission remains busy", "reason", "api_same_run_prior_not_completed")
		return nil, stop.APIBusy
	}
	if old.TurnID == key.TurnID || rec.finalized == nil {
		return nil, stop.APIBusy
	}
	return &PriorRef{Key: old, identity: rec.identity, Proof: rec.finalized}, nil
}

func (r *Runtime) RegistryActive(run string) bool { return r.registry.IsActive(run) }

type RunSpec struct {
	Key      FullKey
	Prior    *PriorRef
	Task     func(ctx context.Context) (core.TurnOutcome, error)
	OnJoined func(joined Completion) *Finalized
}

type Installed struct {
	Cancel   func()
	Joined   *joinCell
	key      FullKey
	identity *tag
	prior    *FullKey
	replaced *controlRecord
}

func (i Installed) Wait(ctx context.Context) (JoinState, error) {
	for {
		state, changed := i.Joined.snapshot()
		if state.Joined() {
			return state, nil
		}
		if state.TimedOut() {
			return state, stop.APIUnconfirmed
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return state, stop.APIUnconfirmed
		}
	}
}

func (r *Runtime) Install(spec RunSpec) (Installed, error) {
	r.mu.Lock()
	if spec.Prior != nil {
		rec, ok := r.controls[spec.Prior.Key]
		if !ok || rec.identity != spec.Prior.identity || rec.finalized != spec.Prior.Proof {
			r.mu.Unlock()
			return Installed{}, stop.APIBusy
		}
	}
	ticket, err := r.registry.SpawnTracked(core.RunTurnKey{RunID: spec.Key.RunID, TurnID: spec.Key.TurnID}, spec.Task)
	if err != nil {
		r.mu.Unlock()
		return Installed{}, stop.APIBusy
	}
	cell := newJoinCell()
	id := &tag{}
	inst := Installed{Cancel: ticket.Cancel, Joined: cell, key: spec.Key, identity: id}
	if spec.Prior != nil {
		inst.prior, inst.replaced = &spec.Prior.Key, r.controls[spec.Prior.Key]
		delete(r.controls, spec.Prior.Key)
	}
	r.controls[spec.Key] = &controlRecord{identity: id, cancel: ticket.Cancel, joined: cell}
	r.mu.Unlock()
	r.startOwner(spec, ticket, cell, id)
	return inst, nil
}

func (r *Runtime) uninstall(inst Installed) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.controls[inst.key]
	if !ok || rec.identity != inst.identity {
		return
	}
	delete(r.controls, inst.key)
	if inst.prior != nil {
		r.controls[*inst.prior] = inst.replaced
	}
}

type ticketResult struct {
	outcome core.TurnOutcome
	err     error
}

func (r *Runtime) own(spec RunSpec, ticket *core.RunTicket, cell *joinCell, id *tag) {
	var proof *Finalized
	defer func() {
		if p := recover(); p != nil {
			slog.Error("api bot completion owner panicked")
			proof = nil
		}
		r.race("api_same_run_proof_before_cas", spec.Key.RunID)
		r.mu.Lock()
		defer r.mu.Unlock()
		rec, ok := r.controls[spec.Key]
		if !ok || rec.identity != id {
			return
		}
		rec.ownerExited = true
		if proof != nil && !r.ShuttingDown() && cell.get().CompletedOrFailed() {
			rec.finalized = proof
		}
	}()
	ch := make(chan ticketResult, 1)
	go func() {
		defer gosafe.Recover("runtime.Runtime.own")
		o, err := ticket.Join()
		ch <- ticketResult{o, err}
	}()
	var state JoinState
	select {
	case res := <-ch:
		state = mapJoinResult(res.outcome, res.err)
	case <-r.shutdown.Done():
		ticket.Cancel()
		timer := time.NewTimer(r.joinTimeout)
		select {
		case res := <-ch:
			state = mapJoinResult(res.outcome, res.err)
		case <-timer.C:
			state = JoinState{kind: joinTimedOut}
			slog.Warn("API bot task join exceeded shutdown deadline; outcome remains unconfirmed")
		}
		timer.Stop()
	}
	cell.set(state)
	if state.JoinedOK() && spec.OnJoined != nil {
		proof = spec.OnJoined(state.completion)
	}
}
