package health

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func ReadRoleState(ctx context.Context, s *db.CoreStore, role store.Role, fault func(store.Role) *string) RoleState {
	rec, err := store.RecordRole(ctx, s, role)
	if err != nil {
		slog.Warn("role_state: could not read the role state", "role", role.AsStr(), "error", err)
		return DecideRole(RoleEvidence{ReadFailed: true})
	}
	e := RoleEvidence{BotID: rec.BotID, Status: rec.Status}
	if rec.BotID != nil && rec.Status != "needs_login" && rec.Status != "waiting_quota" {
		botID := *rec.BotID
		err := s.Read(func(q db.CoreConn) error {
			bot, err := db.Fetch[db.Bot](ctx, q, botID)
			if err != nil {
				e.BotLookupFailed = true
				return nil
			}
			e.BotLive = bot != nil && bot.DeletedAt == nil
			if !e.BotLive {
				return nil
			}
			run, err := db.ActiveRun(ctx, q, botID)
			if err != nil {
				e.RunLookupFailed = true
				return nil
			}
			e.HasActiveRun = run != nil
			return nil
		})
		if err != nil {
			e.BotLookupFailed = true
		}
	}
	if fault != nil {
		e.Fault = fault(role)
	}
	return DecideRole(e)
}
