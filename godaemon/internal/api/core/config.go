package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
)

var (
	ErrDuplicateProject = errors.New("duplicate")
	ErrNoProject        = errors.New("no-project")
	ErrNoBot            = errors.New("no-bot")
	ErrChromeUserOnly   = errors.New("claude-chrome-user-only")
)

type ProjectionRefused struct {
	Detail   string
	Bots     []string
	Projects []string
}

func (e *ProjectionRefused) Error() string { return e.Detail }

type ConfigInvalid struct{ Message string }

func (e *ConfigInvalid) Error() string { return e.Message }

type NotInConfig struct{ Message string }

func (e *NotInConfig) Error() string { return e.Message }

type DeleteRefused struct{ Message string }

func (e *DeleteRefused) Error() string { return e.Message }

type NewProjectCfg struct {
	ID, Path, Label, Host string
}

type ProjectPatch struct {
	ManagerBotID       *string
	Mode               *string
	Label              *string
	HandedOffTo        **string
	RolePolicy         *map[string]runtimepolicy.RuntimeSettings
	Deputy             **relay.DeputyCfg
	SpecialistDispatch *bool
	WorkMode           *bool
	Relocate           *Relocation
	Precondition       func(context.Context) error
}

type ConfigWriter interface {
	CreateProject(ctx context.Context, p NewProjectCfg) error
	PatchProject(ctx context.Context, projectID string, p ProjectPatch) error
	RestoreProjectPath(ctx context.Context, projectID string, r Relocation) error
	DeleteProject(ctx context.Context, projectID string, held map[string]bool) error
	DeleteBot(ctx context.Context, botID string) error
	BotEntryJSON(ctx context.Context, projectID, botID string) *string
	CreateBot(ctx context.Context, projectID string, b NewBotCfg) (CreatedBot, error)
	PatchBot(ctx context.Context, botID string, p BotPatch) error
	AddBotEntry(ctx context.Context, projectID string, b config.BotCfg) error
	RemoveBotEntry(ctx context.Context, projectID, botID string) error
	SetBotForkFrom(ctx context.Context, projectID, botID string, forkFrom *string) error
}

func cfgErr(err error) *ports.LcError {
	if errors.Is(err, config.ErrConfigChangedOnDisk) {
		return conflict("config.toml changed on disk; nothing was written", map[string]any{
			"reason": "config_changed_on_disk", "config_written": false, "retryable": true,
			"message": "config.toml 在這次寫入之前被手改了，這次沒有寫入；請重送同一個請求",
		})
	}
	var ci *ConfigInvalid
	if errors.As(err, &ci) {
		return badValue(map[string]any{"error": "config_invalid", "message": ci.Message, "config_written": false})
	}
	return up(err)
}

func projectionErr(err error) *ports.LcError {
	var r *ProjectionRefused
	if errors.As(err, &r) {
		return conflict("projection_refused", map[string]any{
			"reason":         "projection_refused",
			"message":        fmt.Sprintf("%s（這次的變更沒有寫進 config.toml：處理完 DB 那邊的落差，或改小這次的範圍，再重送同一個請求）", r.Detail),
			"config_written": false,
			"bots":           nonNilStrings(r.Bots),
			"projects":       nonNilStrings(r.Projects),
		})
	}
	return cfgErr(err)
}

func deleteErr(err error) *ports.LcError {
	var n *NotInConfig
	if errors.As(err, &n) {
		return conflict("not_in_config", map[string]any{"message": n.Message})
	}
	var r *DeleteRefused
	if errors.As(err, &r) {
		return conflict("delete_refused", map[string]any{"message": r.Message})
	}
	return cfgErr(err)
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}
