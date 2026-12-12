package runwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/spawnhints"
)

type IntentStore struct {
	Store *intents.Store
}

var _ reconcile.IntentStore = IntentStore{}

func intentOf(i intents.Intent) reconcile.Intent {
	return reconcile.Intent{
		ID:          i.ID,
		Kind:        i.Kind,
		SubjectID:   i.SubjectID,
		Host:        i.Host,
		PayloadJSON: i.PayloadJSON,
		Step:        i.Step,
		Status:      i.Status,
		OwnerBoot:   i.OwnerBoot,
		Attempts:    i.Attempts,
	}
}

func intentsOf(rows []intents.Intent, err error) ([]reconcile.Intent, error) {
	if err != nil {
		return nil, err
	}
	out := make([]reconcile.Intent, len(rows))
	for i, row := range rows {
		out[i] = intentOf(row)
	}
	return out, nil
}

func (s IntentStore) ExpireOverdue(ctx context.Context, now, boot string, knownHosts []string) ([]reconcile.Intent, error) {
	return intentsOf(s.Store.ExpireOverdue(ctx, now, boot, knownHosts))
}

func (s IntentStore) SweepFinished(ctx context.Context) error {
	_, err := s.Store.SweepFinished(ctx)
	return err
}

func (s IntentStore) Open(ctx context.Context) ([]reconcile.Intent, error) {
	return intentsOf(s.Store.Open(ctx))
}

func (s IntentStore) Claim(ctx context.Context, id, boot string) (bool, error) {
	return s.Store.Claim(ctx, id, boot)
}

func (s IntentStore) ClaimPromoteRecovery(ctx context.Context, id, boot string) (bool, error) {
	return s.Store.ClaimPromoteRecovery(ctx, id, boot)
}

func (s IntentStore) RecordPromoteRecoveryFailure(ctx context.Context, id, boot, why string) (bool, error) {
	return s.Store.RecordPromoteRecoveryFailure(ctx, id, boot, why)
}

func (s IntentStore) Get(ctx context.Context, id string) (*reconcile.Intent, error) {
	row, err := s.Store.Get(ctx, id)
	if err != nil || row == nil {
		return nil, err
	}
	out := intentOf(*row)
	return &out, nil
}

func (s IntentStore) RecordFailure(ctx context.Context, id, why string) (bool, error) {
	return s.Store.RecordFailure(ctx, id, why)
}

func (s IntentStore) RecordFailureOnOwned(ctx context.Context, id, boot, why string) (bool, error) {
	return s.Store.RecordFailureOnOwned(ctx, id, boot, why)
}

func (s IntentStore) Abandon(ctx context.Context, id, why string) error {
	_, err := s.Store.Abandon(ctx, id, why)
	return err
}

func (s IntentStore) Complete(ctx context.Context, id string) error {
	_, err := s.Store.Complete(ctx, id)
	return err
}

type RestartHold struct {
	Holds *intents.Holds
}

var _ reconcile.RestartHold = RestartHold{}

func (h RestartHold) RetainOpen(ids []string) {
	open := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		open[id] = struct{}{}
	}
	h.Holds.RetainOpen(open)
}

func (h RestartHold) ReleaseIntent(id string) { h.Holds.ReleaseIntent(id) }

type SpawnHints struct {
	Store spawnhints.Store
}

var _ reconcile.SpawnHintStore = SpawnHints{}

func (s SpawnHints) PruneStale(ctx context.Context) { s.Store.PruneStale(ctx) }

func (s SpawnHints) PruneDeadClaims(ctx context.Context, host, session string, livePanes []string) {
	s.Store.PruneDeadClaims(ctx, host, session, livePanes)
}

func (s SpawnHints) ForHost(ctx context.Context, host, session string) (map[string]string, error) {
	owners, err := s.Store.ForHost(ctx, host)
	if err != nil {
		return nil, err
	}
	claims, err := s.Store.ClaimsForSession(ctx, host, session)
	if err != nil {
		return nil, err
	}
	for pane, bot := range claims {
		owners[pane] = bot
	}
	return owners, nil
}

func (s SpawnHints) Consume(ctx context.Context, host, paneID string) {
	s.Store.Consume(ctx, host, paneID)
}
