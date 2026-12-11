package quota

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexstatus"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type CodexPaneRow struct {
	RunID    string
	PaneID   string
	Identity *string
	ScreenAt *string
}

type CodexIdentity struct {
	Name string
	Kind string
	Env  map[string]string
}

type CodexRefreshDeps[F any] interface {
	Fence(ctx context.Context, host string) (F, bool)
	IsCurrent(ctx context.Context, fence F) bool
	RunningCodexPanes(ctx context.Context, host string) ([]CodexPaneRow, error)
	QuotaBase(ctx context.Context, host, kind string, identity *string) string
	PaneReadVisible(ctx context.Context, fence F, paneID string, lines int) (string, error)
	RecordFooterFromScreen(ctx context.Context, runID, screen string)
	StatusLineSighting(host, paneID, reading string) qm.Sighting
	StoredQuota(key string) (*qm.Quota, bool)
	SetFenced(ctx context.Context, host, base string, q *qm.Quota, fence F) error
	ToolsDetected(ctx context.Context, host string) bool
	DetectTools(ctx context.Context, host string) error
	CachedPath(ctx context.Context, host, tool string) (string, bool)
	CodexRPC(ctx context.Context, host string, codexHome *string, method string, params any) (any, error)
	Identities(ctx context.Context, host string) []CodexIdentity
	IdentityHomeDir(ctx context.Context, host, name, kind, envKey string) (*string, error)
	Now() time.Time
}

func RefreshCodexFromPanes[F any](ctx context.Context, d CodexRefreshDeps[F], host string) int {
	fence, ok := d.Fence(ctx, host)
	if !ok {
		return 0
	}
	rows, err := d.RunningCodexPanes(ctx, host)
	if err != nil {
		return 0
	}
	wrote := 0
	seen := map[string]bool{}
	for _, r := range rows {
		base := d.QuotaBase(ctx, host, "codex", r.Identity)
		text, err := d.PaneReadVisible(ctx, fence, r.PaneID, 60)
		if err != nil {
			continue
		}
		d.RecordFooterFromScreen(ctx, r.RunID, text)
		if seen[base] {
			continue
		}
		parsed, ok := codexstatus.ParseStatusQuota(text)
		if !ok {
			continue
		}
		seen[base] = true
		reading := fmt.Sprintf("%s/%s", fmtOptF64(parsed.FiveHourLeft), fmtOptF64(parsed.WeeklyLeft))
		sighting := d.StatusLineSighting(host, r.PaneID, reading)
		stored, _ := d.StoredQuota(qm.QuotaKey(host, base))
		var screenAt *time.Time
		if r.ScreenAt != nil {
			if t, ok := parseUTC(*r.ScreenAt); ok {
				screenAt = &t
			}
		}
		now := d.Now()
		var storedFive, storedWeek *qm.Window
		if stored != nil {
			storedFive, storedWeek = stored.FiveHour, stored.SevenDay
		}
		five := qm.PaneWindowUsed(usedOf(parsed.FiveHourLeft), storedFive, 5*time.Hour, screenAt, sighting, now)
		weekly := qm.PaneWindowUsed(usedOf(parsed.WeeklyLeft), storedWeek, 7*24*time.Hour, screenAt, sighting, now)
		status := qm.CodexStatusQuota{FiveHourLeft: leftOf(five), WeeklyLeft: leftOf(weekly)}
		q := qm.QuotaFromCodexStatus(status, r.Identity)
		if q == nil {
			continue
		}
		if err := d.SetFenced(ctx, host, base, q, fence); err != nil {
			break
		}
		wrote++
	}
	return wrote
}

func usedOf(left *float64) *float64 {
	if left == nil {
		return nil
	}
	u := 100 - *left
	if u < 0 {
		u = 0
	} else if u > 100 {
		u = 100
	}
	return &u
}

func leftOf(used *float64) *float64 {
	if used == nil {
		return nil
	}
	l := 100 - *used
	return &l
}

func fmtOptF64(v *float64) string {
	if v == nil {
		return "None"
	}
	return fmt.Sprintf("Some(%v)", *v)
}

func RefreshCodex[F any](ctx context.Context, d CodexRefreshDeps[F], host string) (bool, error) {
	fence, ok := d.Fence(ctx, host)
	if !ok {
		return false, fmt.Errorf("unknown host `%s`", host)
	}
	if host != qm.LocalHost {
		if !d.ToolsDetected(ctx, host) {
			if err := d.DetectTools(ctx, host); err != nil {
				return false, err
			}
		}
		if !d.IsCurrent(ctx, fence) {
			return false, fmt.Errorf("host `%s` changed before its codex quota probe", host)
		}
		if _, ok := d.CachedPath(ctx, host, "codex"); !ok {
			return false, nil
		}
	}
	r, err := d.CodexRPC(ctx, host, nil, "account/rateLimits/read", map[string]any{})
	if err != nil {
		if strings.Contains(err.Error(), "is not installed") {
			return false, nil
		}
		return false, err
	}
	q := qm.QuotaFromCodex(r)
	if q == nil {
		return false, fmt.Errorf("unexpected rateLimits shape: %v", r)
	}
	if err := d.SetFenced(ctx, host, "codex", q, fence); err != nil {
		return false, err
	}
	RefreshCodexIdentities(ctx, d, host, fence)
	return true, nil
}

func RefreshCodexIdentities[F any](ctx context.Context, d CodexRefreshDeps[F], host string, fence F) {
	for _, idn := range d.Identities(ctx, host) {
		if idn.Kind != "codex" || qm.IdentitySharesDefault("codex", idn.Env) {
			continue
		}
		home, err := d.IdentityHomeDir(ctx, host, idn.Name, "codex", "CODEX_HOME")
		if err != nil || home == nil {
			continue
		}
		r, err := d.CodexRPC(ctx, host, home, "account/rateLimits/read", map[string]any{})
		if err != nil {
			continue
		}
		q := qm.QuotaFromCodex(r)
		if q == nil {
			continue
		}
		name := idn.Name
		base := d.QuotaBase(ctx, host, "codex", &name)
		if err := d.SetFenced(ctx, host, base, q, fence); err != nil {
			return
		}
	}
}
