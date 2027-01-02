package core

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
)

type LiveOutcomeKind int

const (
	LiveApplied LiveOutcomeKind = iota
	LiveBookkeepingPending
	LiveFailed
)

type LiveOutcome struct {
	Kind   LiveOutcomeKind
	Reason string
}

type BotPatching interface {
	FleetOperatorOver(ctx context.Context, caller string, target db.Bot) (bool, error)
	ModelOnlyPatch(ctx context.Context, caller, target string) (bool, error)
	LaunchRev(bot db.Bot) string
	StampLaunchRevIfMissing(ctx context.Context, run db.Run, bot db.Bot) error
	LaunchRevStale(bot db.Bot, run db.Run) bool
	ApplyLiveInterrupting(ctx context.Context, botID string, fields []string, baseline, target string) (LiveOutcome, bool)
	IsBusyReason(reason string) bool
	DeferLive(botID string, fields []string, baseline, target string, waitForTurnEnd bool) bool
	RelabelTab(botID string)
}

type BotPatch struct {
	Role            **string
	Identity        **string
	Env             *map[string]string
	Model           **string
	Effort          **string
	Fast            *bool
	Persona         **string
	Args            *[]string
	KeepChrome      bool
	ClaudeChrome    *bool
	Autostart       *bool
	Name            *string
	InjectHooks     *bool
	AutoApprove     *bool
	ManagerUse      *bool
	Track           **string
	RuntimeOverride **runtimepolicy.RuntimeSettings
}
