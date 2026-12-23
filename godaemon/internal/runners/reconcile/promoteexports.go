package reconcile

import "context"

func (r *PromoteRecovery) SeedSessionRun(ctx context.Context, childID, newID, sessionID, dest string) error {
	return r.seedSessionRun(ctx, childID, newID, sessionID, dest)
}
