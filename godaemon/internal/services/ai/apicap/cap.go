package apicap

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

const spentSQL = `SELECT COALESCE(SUM(
            CASE WHEN state='recorded' THEN COALESCE(estimated_microusd, 0)
                 WHEN state='reserved' THEN reserved_microusd
                 WHEN state='unknown' THEN COALESCE(estimated_microusd, reserved_microusd)
                 ELSE 0 END
         ), 0)
         FROM api_bot_attempts
         WHERE provider = ? AND created_at >= ? AND state IN ('recorded', 'reserved', 'unknown')`

func SpentMicrousd(ctx context.Context, db *sql.DB, since, provider string) (int64, error) {
	var spent int64
	err := db.QueryRowContext(ctx, spentSQL, provider, since).Scan(&spent)
	return spent, err
}

func satAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

type Refused struct {
	CapUSD   float64
	SpentUSD float64
}

func Check(spentMicrousd, reserveMicrousd int64, capUSD *float64, since *string) *Refused {
	if capUSD == nil || *capUSD < 0 || since == nil || *since == "" {
		return nil
	}
	capMicro := int64(math.Round(*capUSD * 1_000_000))
	if satAdd(spentMicrousd, max(reserveMicrousd, 0)) > capMicro {
		return &Refused{CapUSD: *capUSD, SpentUSD: float64(spentMicrousd) / 1_000_000}
	}
	return nil
}

func CheckMicro(spentMicrousd, reserveMicrousd, capMicrousd int64) *Refused {
	if satAdd(spentMicrousd, max(reserveMicrousd, 0)) > capMicrousd {
		return &Refused{CapUSD: float64(capMicrousd) / 1_000_000, SpentUSD: float64(spentMicrousd) / 1_000_000}
	}
	return nil
}

func FormatUSDPretty(v float64) string {
	s := strconv.FormatFloat(v, 'f', 4, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if s == "" {
		return "0"
	}
	return s
}

type Optional[T any] struct {
	Present bool
	Value   *T
}

func (o *Optional[T]) UnmarshalJSON(b []byte) error {
	o.Present = true
	if strings.TrimSpace(string(b)) == "null" {
		o.Value = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	o.Value = &v
	return nil
}

type PutRequest struct {
	CapUSD                          Optional[float64] `json:"cap_usd"`
	TurnTimeoutSecs                 *uint64           `json:"turn_timeout_secs"`
	MaxAPICallsPerTurn              *uint32           `json:"max_api_calls_per_turn"`
	AutoLowerEffortTurnCostMicrousd Optional[uint64]  `json:"auto_lower_effort_turn_cost_microusd"`
}

type Limits struct {
	TotalCapUSD                     *float64
	TotalCapSince                   *string
	TurnTimeoutSecs                 uint64
	CommandTimeoutSecs              uint64
	MaxAPICallsPerTurn              uint32
	AutoLowerEffortTurnCostMicrousd *uint64
	ClearToolUsesAtInputTokens      any
}

func Validate(body PutRequest, current Limits) string {
	if body.CapUSD.Value != nil {
		c := *body.CapUSD.Value
		if c < 0 || math.IsInf(c, 0) || math.IsNaN(c) {
			return "invalid_cap_usd"
		}
	}
	if t := body.TurnTimeoutSecs; t != nil {
		if *t < 1 || *t > 3600 {
			return "invalid_turn_timeout_secs"
		}
		if current.CommandTimeoutSecs > *t {
			return "turn_timeout_below_command_timeout"
		}
	}
	if n := body.MaxAPICallsPerTurn; n != nil && (*n < 1 || *n > 64) {
		return "invalid_max_api_calls_per_turn"
	}
	if v := body.AutoLowerEffortTurnCostMicrousd.Value; v != nil && *v > math.MaxInt64 {
		return "invalid_auto_lower_effort_turn_cost_microusd"
	}
	return ""
}

func Apply(b *Limits, body PutRequest, now string) {
	if body.CapUSD.Present {
		if body.CapUSD.Value != nil {
			c := *body.CapUSD.Value
			b.TotalCapUSD, b.TotalCapSince = &c, &now
		} else {
			b.TotalCapUSD, b.TotalCapSince = nil, nil
		}
	}
	if body.TurnTimeoutSecs != nil {
		b.TurnTimeoutSecs = *body.TurnTimeoutSecs
	}
	if body.MaxAPICallsPerTurn != nil {
		b.MaxAPICallsPerTurn = *body.MaxAPICallsPerTurn
	}
	if body.AutoLowerEffortTurnCostMicrousd.Present {
		v := body.AutoLowerEffortTurnCostMicrousd.Value
		if v == nil || *v == 0 {
			b.AutoLowerEffortTurnCostMicrousd = nil
		} else {
			n := *v
			b.AutoLowerEffortTurnCostMicrousd = &n
		}
	}
}

func Body(l Limits, spentUSD float64) map[string]any {
	return map[string]any{
		"cap_usd":                              l.TotalCapUSD,
		"since":                                l.TotalCapSince,
		"spent_usd":                            spentUSD,
		"turn_timeout_secs":                    l.TurnTimeoutSecs,
		"max_api_calls_per_turn":               l.MaxAPICallsPerTurn,
		"auto_lower_effort_turn_cost_microusd": l.AutoLowerEffortTurnCostMicrousd,
		"clear_tool_uses_at_input_tokens":      l.ClearToolUsesAtInputTokens,
	}
}
