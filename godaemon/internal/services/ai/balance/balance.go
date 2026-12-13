package balance

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

const DefaultAdminKeyFile = "~/.config/agents-manager/anthropic-admin-key"

var (
	ErrBadAnchor  = errors.New("balance anchor is not an RFC3339 timestamp")
	ErrNoOfficial = errors.New("official cost reports are not wired")
)

type LocalError struct{ Err error }

func (e LocalError) Error() string { return "failed to query local attempts: " + e.Err.Error() }
func (e LocalError) Unwrap() error { return e.Err }

type CalcError struct{ Err error }

func (e CalcError) Error() string { return "calculation error: " + e.Err.Error() }
func (e CalcError) Unwrap() error { return e.Err }

type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

type Source struct {
	DB       Querier
	Files    ports.LocalFS
	DataDir  string
	Keys     claudeapi.Keys
	Official *Official
	Now      func() time.Time
}

func (s Source) attempts(ctx context.Context, provider, since string) ([]Attempt, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT created_at,
                COALESCE(CASE WHEN state='recorded' THEN estimated_microusd
                              WHEN state='unknown' THEN COALESCE(estimated_microusd, reserved_microusd)
                              ELSE 0 END, 0),
                (state='unknown' AND estimated_microusd IS NULL)
         FROM api_bot_attempts
         WHERE provider = ? AND created_at >= ? AND state IN ('recorded', 'unknown')
         ORDER BY created_at ASC`, provider, since)
	if err != nil {
		return nil, LocalError{err}
	}
	defer rows.Close()
	var out []Attempt
	for rows.Next() {
		var a Attempt
		if err := rows.Scan(db.StrictDests(&a.At, &a.MicroUSD, &a.Uncertain)...); err != nil {
			return nil, LocalError{err}
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, LocalError{err}
	}
	if from, ok := rstime.ParseRFC3339(since); ok {
		for _, e := range claudeapi.ReadProviderSpendSince(ctx, s.Files, s.DataDir, from, provider) {
			out = append(out, Attempt{At: e.At, MicroUSD: e.MicroUSD, Uncertain: e.Uncertain, FromSpend: true})
		}
	}
	return out, nil
}

func (s Source) Claude(ctx context.Context, cfg config.ClaudeAPICfg) (map[string]any, error) {
	now := s.Now().UTC()
	asOf := iso(now)
	if cfg.BalanceAnchorUSD == nil || cfg.BalanceAnchorAt == nil {
		return map[string]any{"configured": false, "as_of": asOf}, nil
	}
	at, ok := rstime.ParseRFC3339(*cfg.BalanceAnchorAt)
	if !ok {
		return nil, ErrBadAnchor
	}
	anchor := at.Instant.UTC()
	path := DefaultAdminKeyFile
	if cfg.AdminKeyFile != nil {
		path = *cfg.AdminKeyFile
	}
	key, err := s.Keys.ReadKey(ctx, path)
	if err != nil {
		slog.Warn("claude-api admin key unreadable", "error", err)
		key = ""
	} else if s.Official == nil {
		return nil, ErrNoOfficial
	}
	local, err := s.attempts(ctx, claudeapi.ProviderAnthropic, iso(startOfDay(anchor)))
	if err != nil {
		return nil, err
	}
	apiError := ""
	var calc Calculation
	hourlyOK := false
	if key == "" {
		apiError = "admin key unavailable"
	} else {
		start := iso(later(ceilToHour(anchor), floorToHour(now).AddDate(0, 0, -30)))
		buckets, refreshed, err := s.Official.analyticsCost(ctx, key, start, iso(floorToHour(now).Add(time.Hour)))
		if err != nil {
			slog.Warn("analytics cost unavailable, falling back to cost_report", "error", err)
			apiError = err.Error()
		} else {
			var through *time.Time
			if refreshed != nil {
				if t, err := parseStamp(*refreshed); err == nil {
					through = &t
				}
			}
			if calc, err = hourly(*cfg.BalanceAnchorUSD, anchor, buckets, through, local, now); err != nil {
				return nil, CalcError{err}
			}
			hourlyOK = true
		}
	}
	if !hourlyOK {
		var buckets []Bucket
		if next := startOfNextDay(anchor); next.Before(startOfDay(now)) && key != "" {
			got, err := s.Official.costReport(ctx, key, iso(next))
			if err != nil {
				slog.Warn("cost_report unavailable", "error", err)
				apiError = err.Error()
			}
			buckets = got
		}
		if calc, err = daily(*cfg.BalanceAnchorUSD, anchor, buckets, local, now); err != nil {
			return nil, CalcError{err}
		}
	}
	body := calc.body()
	body["as_of"] = asOf
	if apiError != "" {
		body["error"] = apiError
	}
	return body, nil
}

func (s Source) Gemini(ctx context.Context, cfg config.GeminiCfg) (map[string]any, error) {
	body := map[string]any{"enabled": cfg.Enabled, "configured": false, "as_of": iso(s.Now())}
	if !cfg.Enabled || cfg.BalanceAnchorUSD == nil || cfg.BalanceAnchorAt == nil {
		return body, nil
	}
	at, ok := rstime.ParseRFC3339(*cfg.BalanceAnchorAt)
	if !ok {
		return nil, ErrBadAnchor
	}
	local, err := s.attempts(ctx, claudeapi.ProviderGemini, at.ISOMillis())
	if err != nil {
		return nil, err
	}
	spent, uncertainCalls := 0.0, 0
	for _, a := range local {
		if a.Uncertain {
			uncertainCalls++
		} else {
			spent += a.usd()
		}
	}
	remaining := *cfg.BalanceAnchorUSD - spent
	body["configured"] = true
	body["anchor"] = map[string]any{"usd": *cfg.BalanceAnchorUSD, "at": *cfg.BalanceAnchorAt}
	body["spent_usd"] = spent
	body["remaining_usd"] = remaining
	body["uncertain_usd"] = 0.0
	body["remaining_floor_usd"] = remaining
	body["uncertain_calls"] = uncertainCalls
	return body, nil
}

func (s Source) OpenAI(ctx context.Context, cfg config.OpenAICfg) (map[string]any, error) {
	body := map[string]any{"enabled": cfg.Enabled, "configured": false, "as_of": iso(s.Now())}
	if !cfg.Enabled || cfg.BalanceAnchorUSD == nil || cfg.BalanceAnchorAt == nil {
		return body, nil
	}
	at, ok := rstime.ParseRFC3339(*cfg.BalanceAnchorAt)
	if !ok {
		return nil, ErrBadAnchor
	}
	local, err := s.attempts(ctx, claudeapi.ProviderOpenAI, at.ISOMillis())
	if err != nil {
		return nil, err
	}
	spent, uncertain := 0.0, 0.0
	uncertainCalls := 0
	for _, a := range local {
		if a.Uncertain {
			uncertain += a.usd()
			if a.FromSpend {
				uncertainCalls++
			}
		} else {
			spent += a.usd()
		}
	}
	remaining := *cfg.BalanceAnchorUSD - spent
	body["configured"] = true
	body["anchor"] = map[string]any{"usd": *cfg.BalanceAnchorUSD, "at": *cfg.BalanceAnchorAt}
	body["spent_usd"] = spent
	body["remaining_usd"] = remaining
	body["uncertain_usd"] = uncertain
	body["remaining_floor_usd"] = remaining - uncertain
	body["uncertain_calls"] = uncertainCalls
	return body, nil
}
