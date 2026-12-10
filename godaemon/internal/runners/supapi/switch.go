package supapi

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	SwitchCooldownSecs int64 = 30 * 60
	MaxAutoSwitches    int64 = 1
)

type SwitchPorts interface {
	QuotaResetAt(ctx context.Context, identity string) *string
	RecordModel(ctx context.Context, botID, model, effort string) error
	ApplyLiveSetting(ctx context.Context, botID string, keys []string) bool
	StopBot(ctx context.Context, botID string) error
	StartManager(ctx context.Context, note string) error
}

type Switch struct {
	Store *db.CoreStore
	Ports SwitchPorts
	Emit  func(kind string, payload map[string]any)
	Spawn func(generation int64)
}

var _ Switcher = (*Switch)(nil)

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
		return "", up(err)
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

func pastNow(iso *string) bool {
	return iso != nil && responder.Past(*iso)
}

func futureNow(iso *string) bool {
	return iso != nil && !responder.Past(*iso)
}

func (w *Switch) SwitchCandidate(ctx context.Context, next, reason string, resetAt *string) (bool, error) {
	sup, err := store.GetOrInit(ctx, w.Store)
	if err != nil {
		return false, up(err)
	}
	if sup.BotID == nil {
		return false, conflict("supervisor is not set up", map[string]any{"reason": "not_configured"})
	}
	botID := *sup.BotID
	if sup.ActiveModel == next {
		return false, nil
	}
	liveness, err := ManagerLiveness(ctx, w.Store, botID)
	if err != nil {
		return false, err
	}
	if liveness != "idle" && liveness != "stopped" {
		return false, conflict("the supervisor is mid-turn; a model switch now would eat its next message", map[string]any{"reason": "busy", "liveness": liveness})
	}
	if pastNow(sup.CooldownUntil) {
		_ = store.ClearFallbackBudget(ctx, w.Store)
	}
	sup, err = store.GetOrInit(ctx, w.Store)
	if err != nil {
		return false, up(err)
	}
	if sup.FallbackTries >= MaxAutoSwitches && futureNow(sup.CooldownUntil) {
		_ = store.SetQuotaReset(ctx, w.Store, w.Ports.QuotaResetAt(ctx, sup.Identity))
		detail := "cc0 的兩個候選都試過了，等額度恢復再重試（不會再自動切換）"
		_ = store.SetStatus(ctx, w.Store, "waiting_quota", &detail)
		w.Emit("supervisor_changed", map[string]any{"status": "waiting_quota"})
		return false, nil
	}

	next = responder.Candidate(next)
	model := runaux.CanonicalModel("claude", next)
	if err := w.Ports.RecordModel(ctx, botID, model, sup.Effort); err != nil {
		return false, &ports.LcError{Kind: ports.LcUpstream, Message: "could not record the model switch in config.toml; not switched, will retry: " + err.Error()}
	}

	applied := liveness == "idle" && w.Ports.ApplyLiveSetting(ctx, botID, []string{"model", "effort"})
	cooldown := db.IsoIn(SwitchCooldownSecs)
	gen, err := store.SetActiveModel(ctx, w.Store, next, &cooldown)
	if err != nil {
		return false, up(err)
	}
	_ = store.SetQuotaReset(ctx, w.Store, resetAt)
	restarted := false
	if !applied && liveness == "idle" {
		again, err := ManagerLiveness(ctx, w.Store, botID)
		if err != nil {
			again = "busy"
		}
		if again == "idle" {
			if err := w.Ports.StopBot(ctx, botID); err != nil {
				slog.Warn("could not stop the supervisor to apply the model switch", "error", err)
			}
			if err := w.Ports.StartManager(ctx, fmt.Sprintf("switched to %s: %s（重啟套用）", next, reason)); err != nil {
				slog.Warn("restart after the model switch failed; leaving it to the watchdog", "error", err)
			} else {
				restarted = true
			}
		}
	}
	if !restarted {
		detail := fmt.Sprintf("switched to %s: %s", next, reason)
		_ = store.SetStatus(ctx, w.Store, "", &detail)
	}
	slog.Info("supervisor candidate switched", "model", next, "reason", reason, "applied", applied, "restarted", restarted)
	w.Emit("supervisor_changed", map[string]any{"model": next, "generation": gen, "applied_live": applied, "restarted": restarted})
	w.Spawn(gen)
	return true, nil
}
