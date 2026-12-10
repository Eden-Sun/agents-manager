package apicap

import (
	"context"
	"math"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Limits struct {
	ClaudeUSD   *float64
	ClaudeSince *string
	OpenAIUSD   *float64
	OpenAISince *string
}

type LimitsSource interface {
	CapLimits(ctx context.Context) (Limits, error)
}

type Checker struct {
	Store  *db.CoreStore
	Limits LimitsSource
}

func (c Checker) spent(ctx context.Context, provider, since string) int64 {
	var n int64
	if err := c.Store.Read(func(q db.CoreConn) (err error) {
		n, err = db.ProviderSpentMicrousd(ctx, q, provider, since)
		return err
	}); err != nil {
		return 0
	}
	return n
}

func saturatingAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func (c Checker) AllowedForKind(ctx context.Context, kind string, reserve int64) (bool, float64, float64, error) {
	l, err := c.Limits.CapLimits(ctx)
	if err != nil {
		return false, 0, 0, err
	}
	reserve = max(reserve, 0)
	if kind != kinds.OpenAIAPI {
		if l.ClaudeUSD == nil || *l.ClaudeUSD < 0 || l.ClaudeSince == nil || *l.ClaudeSince == "" {
			return true, 0, 0, nil
		}
		spent := c.spent(ctx, db.ProviderAnthropic, *l.ClaudeSince)
		if saturatingAdd(spent, reserve) > int64(math.Round(*l.ClaudeUSD*1_000_000)) {
			return false, *l.ClaudeUSD, float64(spent) / 1_000_000, nil
		}
		return true, 0, 0, nil
	}
	if l.OpenAIUSD == nil || *l.OpenAIUSD < 0 || math.IsInf(*l.OpenAIUSD, 0) || math.IsNaN(*l.OpenAIUSD) || l.OpenAISince == nil || *l.OpenAISince == "" {
		return true, 0, 0, nil
	}
	capMicro := int64(math.Round(*l.OpenAIUSD * 1_000_000))
	spent := c.spent(ctx, db.ProviderOpenAI, *l.OpenAISince)
	if saturatingAdd(spent, reserve) > capMicro {
		return false, float64(capMicro) / 1_000_000, float64(spent) / 1_000_000, nil
	}
	return true, 0, 0, nil
}

func (c Checker) TotalCapReached(ctx context.Context, kind string) (bool, string, string, error) {
	ok, capUSD, spentUSD, err := c.AllowedForKind(ctx, kind, 0)
	if err != nil || ok {
		return false, "", "", err
	}
	return true, runner.FormatUSDPretty(capUSD), runner.FormatUSDPretty(spentUSD), nil
}

func ReachedError(capUSD, spentUSD string) string {
	return "api_total_cap_reached:cap=" + capUSD + ":spent=" + spentUSD
}

type Starts struct {
	API start.APIBots
}

func StartFailure(r start.APIStart) *string {
	var s string
	switch {
	case r.Refused != "":
		s = "start_failed:" + r.Refused
	case r.ModelFrom != nil || r.ModelTo != nil:
		s = "start_failed:api_model_changed"
	case r.ActiveRun != "":
		s = "start_failed:api_run_already_active"
	case r.Unexpected || r.RunID == "":
		s = "start_failed:api_native_start_unconfirmed"
	default:
		return nil
	}
	return &s
}

func (s Starts) NativeStart(ctx context.Context, bot string) (*string, error) {
	return StartFailure(s.API.NativeStart(ctx, ports.BotID(bot), false)), nil
}
