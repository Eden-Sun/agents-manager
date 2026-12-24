package responder

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

var ErrUnwired = errors.New("responder: 必要的介面未接線，拒絕執行（fail-closed）")

type Lifecycle interface {
	StartBot(ctx context.Context, botID string) error
	StopBot(ctx context.Context, botID string) error
	PromptControlPlane(ctx context.Context, botID, text, requestID, sender string) error
	SpawnController(generation int64)
}

type QuotaSource interface {
	BillingIdentity(ctx context.Context, bot db.Bot) (*string, error)
	QuotaBaseForHost(ctx context.Context, host, kind string, identity *string) string
	RunningModel(ctx context.Context, bot db.Bot) *string
	Reading(key string) (quota.Quota, bool)
	Stale(key string) bool
	NoFiveHour(key string) bool
}

type PromptOut struct {
	TurnID   string
	Delivery string
}

type Prompter interface {
	PromptRelayed(ctx context.Context, botID, text, crid, sender string) (PromptOut, error)
}

type LoginProbe interface {
	PaneShowsLoginProblem(ctx context.Context, run db.Run) *bool
}

type NotifyConfig struct {
	BatchSecs      uint64
	MaxBackoffSecs uint64
}

type OpMutex interface {
	Lock(ctx context.Context) (func(), error)
}

type Deps struct {
	Store        *db.CoreStore
	Clock        ports.Clock
	Deadlines    *health.DeadlineCache
	Lock         OpMutex
	Emit         func(event string, payload map[string]any)
	Lifecycle    Lifecycle
	Quota        QuotaSource
	Prompter     Prompter
	Login        LoginProbe
	Config       func() NotifyConfig
	Faults       func(store.Role) *string
	StartTimeout time.Duration
	StopTimeout  time.Duration
}

const (
	defaultStartTimeout = 300 * time.Second
	defaultStopTimeout  = 180 * time.Second
)

func (d Deps) startTimeout() time.Duration {
	if d.StartTimeout > 0 {
		return d.StartTimeout
	}
	return defaultStartTimeout
}

func (d Deps) stopTimeout() time.Duration {
	if d.StopTimeout > 0 {
		return d.StopTimeout
	}
	return defaultStopTimeout
}

func unwired(parts ...any) bool {
	for _, p := range parts {
		if p == nil {
			return true
		}
		v := reflect.ValueOf(p)
		k := v.Kind()
		nilable := k == reflect.Ptr || k == reflect.Interface || k == reflect.Map || k == reflect.Func || k == reflect.Chan || k == reflect.Slice
		if nilable && v.IsNil() {
			return true
		}
	}
	return false
}
