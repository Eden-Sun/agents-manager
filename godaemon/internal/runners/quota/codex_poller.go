package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const sqlCodexPaneRuns = `SELECT r.id, r.pane_id, CASE WHEN r.runtime_identity IS NULL THEN b.identity ELSE NULLIF(TRIM(r.runtime_identity), '') END,
                COALESCE((SELECT MAX(COALESCE(t.completed_at, t.created_at)) FROM turns t WHERE t.run_id = r.id), r.started_at)
           FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id
          WHERE p.host = ? AND b.kind = 'codex' AND r.state = 'running' AND r.pane_id IS NOT NULL
            AND b.deleted_at IS NULL AND p.handed_off_to IS NULL
          ORDER BY COALESCE((SELECT MAX(t.created_at) FROM turns t WHERE t.run_id = r.id), r.started_at) DESC`

type CodexPaneRun struct {
	RunID    string
	PaneID   string
	Identity *string
	ScreenAt *string
}

func CodexPaneRuns(ctx context.Context, conn db.CoreConn, host string) ([]CodexPaneRun, error) {
	rows, err := conn.QueryContext(ctx, sqlCodexPaneRuns, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CodexPaneRun
	for rows.Next() {
		var r CodexPaneRun
		if err := rows.Scan(db.StrictDests(&r.RunID, &r.PaneID, &r.Identity, &r.ScreenAt)...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type Sightings struct {
	mu sync.Mutex
	m  qm.SightingMap
}

func NewSightings() *Sightings { return &Sightings{m: qm.SightingMap{}} }

func (s *Sightings) Note(host, paneID, line string, now time.Time) qm.Sighting {
	s.mu.Lock()
	defer s.mu.Unlock()
	return qm.NoteSighting(s.m, host+":"+paneID, line, now)
}

type CodexDeps struct {
	Fence     func(ctx context.Context, host string) (*ports.HostFence, error)
	IsCurrent func(ctx context.Context, fence ports.HostFence) bool
	Tools     interface {
		Snapshot(host string) (tools.HostTools, bool)
	}
	Detect       func(ctx context.Context, host string) error
	KindDisabled func(ctx context.Context, host string) bool
	RPC          func(ctx context.Context, host string, home *string, method string, params any) (any, error)
	IdentityHome func(ctx context.Context, host string, identity *string, kind, varName string) (*string, error)
	Identities   func(ctx context.Context, host string) []tools.Identity
	Base         func(host, kind string, identity *string) string
	Store        interface {
		SetFenced(host, base string, q qm.Quota, fence *qm.Fence) error
		Get(key string) (qm.Quota, bool)
		SetErrorReason(host, base, reason string, fence *qm.Fence) bool
	}
	Runs         func(ctx context.Context, host string) ([]CodexPaneRun, error)
	ReadPane     func(ctx context.Context, fence ports.HostFence, paneID string) (string, error)
	RecordFooter func(ctx context.Context, runID, screen string)
	Sightings    *Sightings
	Now          func() time.Time
}

func qmFence(f ports.HostFence) *qm.Fence {
	return &qm.Fence{Host: string(f.HostID), Generation: f.Generation}
}

func optF64(v *float64) string {
	if v == nil {
		return "None"
	}
	return "Some(" + strconv.FormatFloat(*v, 'g', -1, 64) + ")"
}

func usedOf(left *float64) *float64 {
	if left == nil {
		return nil
	}
	u := min(max(100-*left, 0), 100)
	return &u
}

func leftOf(used *float64) *float64 {
	if used == nil {
		return nil
	}
	l := 100 - *used
	return &l
}

func (d CodexDeps) RefreshFromPanes(ctx context.Context, host string) int {
	f, err := d.Fence(ctx, host)
	if err != nil || f == nil {
		return 0
	}
	fence := *f
	rows, err := d.Runs(ctx, host)
	if err != nil {
		slog.Debug("codex statusline quota: query failed", "host", host, "error", err)
		return 0
	}
	wrote := 0
	seen := map[string]struct{}{}
	for _, r := range rows {
		base := d.Base(host, "codex", r.Identity)
		text, err := d.ReadPane(ctx, fence, r.PaneID)
		if err != nil {
			continue
		}
		d.RecordFooter(ctx, r.RunID, text)
		if _, ok := seen[base]; ok {
			continue
		}
		parsed, ok := codexstatus.ParseStatusQuota(text)
		if !ok {
			continue
		}
		seen[base] = struct{}{}
		now := d.Now()
		sighting := d.Sightings.Note(host, r.PaneID, optF64(parsed.FiveHourLeft)+"/"+optF64(parsed.WeeklyLeft), now)
		stored, has := d.Store.Get(qm.QuotaKey(host, base))
		var storedFive, storedSeven *qm.Window
		if has {
			storedFive, storedSeven = stored.FiveHour, stored.SevenDay
		}
		var screenAt *time.Time
		if r.ScreenAt != nil {
			if t, ok := qm.ParseUTC(*r.ScreenAt); ok {
				screenAt = &t
			}
		}
		five := qm.PaneWindowUsed(usedOf(parsed.FiveHourLeft), storedFive, 5*time.Hour, screenAt, sighting, now)
		weekly := qm.PaneWindowUsed(usedOf(parsed.WeeklyLeft), storedSeven, 7*24*time.Hour, screenAt, sighting, now)
		q := qm.QuotaFromCodexStatus(qm.CodexStatusQuota{FiveHourLeft: leftOf(five), WeeklyLeft: leftOf(weekly)}, r.Identity)
		if q == nil {
			continue
		}
		if err := d.Store.SetFenced(host, base, *q, qmFence(fence)); err != nil {
			slog.Debug("codex statusline quota: host superseded; dropping this round", "host", host, "error", err)
			break
		}
		wrote++
	}
	return wrote
}

func (d CodexDeps) RefreshCodex(ctx context.Context, host string) (bool, error) {
	if d.KindDisabled != nil && d.KindDisabled(ctx, host) {
		return false, nil
	}
	f, err := d.Fence(ctx, host)
	if err != nil {
		return false, err
	}
	if f == nil {
		return false, fmt.Errorf("unknown host `%s`", host)
	}
	fence := *f
	if host != qm.LocalHost {
		if _, ok := d.Tools.Snapshot(host); !ok {
			if err := d.Detect(ctx, host); err != nil {
				return false, err
			}
		}
		if !d.IsCurrent(ctx, fence) {
			return false, fmt.Errorf("host `%s` changed before its codex quota probe: %w", host, qm.ErrStaleFence)
		}
		ht, _ := d.Tools.Snapshot(host)
		if t, ok := ht.Tools["codex"]; !ok || t.Path == nil {
			return false, nil
		}
	}
	r, err := d.RPC(ctx, host, nil, "account/rateLimits/read", map[string]any{})
	if err != nil {
		if strings.Contains(err.Error(), "is not installed") {
			return false, nil
		}
		if codexLoginExpired(err) {
			d.noteErrorReason(host, "codex", fence, qm.ErrorReasonLoginExpired)
		}
		return false, err
	}
	q := qm.QuotaFromCodex(r)
	if q == nil {
		raw, _ := json.Marshal(r)
		return false, fmt.Errorf("unexpected rateLimits shape: %s", raw)
	}
	if err := d.Store.SetFenced(host, "codex", *q, qmFence(fence)); err != nil {
		return false, err
	}
	d.refreshIdentities(ctx, host, fence)
	return true, nil
}

func codexLoginExpired(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "token_expired")
}

func (d CodexDeps) noteErrorReason(host, base string, fence ports.HostFence, reason string) {
	d.Store.SetErrorReason(host, base, reason, qmFence(fence))
}

func (d CodexDeps) refreshIdentities(ctx context.Context, host string, fence ports.HostFence) {
	for _, idn := range d.Identities(ctx, host) {
		if idn.Kind != "codex" || qm.IdentitySharesDefault("codex", idn.Env) {
			continue
		}
		name := idn.Name
		home, err := d.IdentityHome(ctx, host, &name, "codex", "CODEX_HOME")
		if err != nil {
			slog.Warn("codex identity quota: CODEX_HOME not resolved", "host", host, "identity", name, "error", err)
			continue
		}
		if home == nil {
			continue
		}
		r, err := d.RPC(ctx, host, home, "account/rateLimits/read", map[string]any{})
		if err != nil {
			if codexLoginExpired(err) {
				d.noteErrorReason(host, d.Base(host, "codex", &name), fence, qm.ErrorReasonLoginExpired)
			}
			slog.Warn("codex identity quota refresh failed", "host", host, "identity", name, "error", err)
			continue
		}
		q := qm.QuotaFromCodex(r)
		if q == nil {
			slog.Warn("codex identity quota: unexpected rateLimits shape", "host", host, "identity", name)
			continue
		}
		if err := d.Store.SetFenced(host, d.Base(host, "codex", &name), *q, qmFence(fence)); err != nil {
			slog.Warn("codex identity quota: dropped", "host", host, "identity", name, "error", err)
			return
		}
	}
}

func (d CodexDeps) PollOnce(ctx context.Context, hosts []string, askServer bool) {
	qm.ForEachHost(hosts, func(host string) {
		if d.KindDisabled != nil && d.KindDisabled(ctx, host) {
			return
		}
		if askServer {
			ok, err := retrySuperseded(ctx, supersededSleep, func() (bool, error) { return d.RefreshCodex(ctx, host) })
			switch {
			case err != nil:
				slog.Warn("codex quota refresh failed", "host", host, "error", err)
			case !ok:
				slog.Info("codex not installed; codex quota stays null", "host", host)
			}
		}
		if n := d.RefreshFromPanes(ctx, host); n > 0 {
			slog.Debug("codex quota read off the status line", "host", host, "panes", n)
		}
	})
}

func (d CodexDeps) Run(ctx context.Context, hosts func(ctx context.Context) []string) {
	var last time.Time
	asked := false
	for {
		askServer := !asked || d.Now().Sub(last) >= qm.CodexPoll
		if askServer {
			last, asked = d.Now(), true
		}
		d.PollOnce(ctx, hosts(ctx), askServer)
		if sleepCtx(ctx, qm.CodexPanePoll) != nil {
			return
		}
	}
}
