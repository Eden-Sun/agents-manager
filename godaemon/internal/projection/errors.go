package projection

import (
	"errors"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type NotInConfig struct{ What string }

func (e *NotInConfig) Error() string {
	return e.What + " 此刻不在 config.toml（可能被外部改寫過）：拒絕刪除，什麼都沒動"
}

type DeleteRefused struct{ Detail string }

func (e *DeleteRefused) Error() string { return "拒絕刪除：" + e.Detail }

type ProjectionRefused struct {
	Detail             string
	Bots               []string
	Projects           []string
	SupervisorChildren []string
	BotLimitExceeded   bool
}

func (e *ProjectionRefused) Error() string { return e.Detail }

func CfgErr(err error) *ports.LcError {
	if errors.Is(err, config.ErrConfigChangedOnDisk) {
		return ports.NewLcConflict("config_changed_on_disk", map[string]any{
			"config_written": false,
			"retryable":      true,
			"message":        "config.toml 在這次寫入之前被手改了，這次沒有寫入；請重送同一個請求",
		})
	}
	var invalid *configcheck.Invalid
	if errors.As(err, &invalid) {
		return &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "config_invalid", "message": invalid.Error(), "config_written": false}}
	}
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func Err(err error) *ports.LcError {
	var refused *ProjectionRefused
	if errors.As(err, &refused) {
		return ports.NewLcConflict("projection_refused", map[string]any{
			"message":        fmt.Sprintf("%s（這次的變更沒有寫進 config.toml：處理完 DB 那邊的落差，或改小這次的範圍，再重送同一個請求）", refused.Detail),
			"config_written": false,
			"bots":           nonNil(refused.Bots),
			"projects":       nonNil(refused.Projects),
		})
	}
	return CfgErr(err)
}

func DeleteErr(err error) *ports.LcError {
	var missing *NotInConfig
	if errors.As(err, &missing) {
		return ports.NewLcConflict("not_in_config", map[string]any{"message": missing.Error()})
	}
	var refused *DeleteRefused
	if errors.As(err, &refused) {
		return ports.NewLcConflict("delete_refused", map[string]any{"message": refused.Error()})
	}
	return CfgErr(err)
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}
