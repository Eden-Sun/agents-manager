package store

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func ManagerLiveness(ctx context.Context, s *db.CoreStore, botID string) (string, error) {
	var (
		run      *db.Run
		inFlight *db.Turn
	)
	err := s.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.ActiveRun(ctx, q, botID)
		if err != nil || run == nil || run.State != "running" || run.AgentStatus == "working" || run.AgentStatus == "blocked" {
			return err
		}
		inFlight, err = db.InFlightTurn(ctx, q, run.ID)
		return err
	})
	switch {
	case err != nil:
		return "", err
	case run == nil:
		return "stopped", nil
	case run.State == "starting":
		return "starting", nil
	case run.State != "running":
		return "stopped", nil
	case run.AgentStatus == "working" || run.AgentStatus == "blocked":
		return "busy", nil
	case inFlight != nil:
		return "busy", nil
	}
	return "idle", nil
}
