package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
)

const (
	SandboxMaxBytes uint64 = 1024 * 1024 * 1024
	RefreshEvery           = 10 * time.Minute
	fullRecheck            = time.Minute
	localHost              = "local"
)

var ErrUnavailable = errors.New("share sandbox usage is unavailable")

var ErrNotWired = errors.New("not_wired")

var errRemoteQuota = fmt.Errorf("%w: %w: remote share quota", ErrUnavailable, ErrNotWired)

type Measured struct {
	WorkspaceBytes uint64
	OutboxBytes    uint64
	Files          uint64
	Truncated      bool
}

func (m Measured) Total() uint64 {
	return addSaturating(m.WorkspaceBytes, m.OutboxBytes)
}

func (m Measured) Full() bool {
	return m.Truncated || m.Total() >= SandboxMaxBytes
}

type Place struct {
	Workspace string
	Outbox    string
	Host      string
	Conn      string
}

type RemoteBudget interface {
	ConnKey(ctx context.Context, host string) (string, bool)
	Measure(ctx context.Context, botID string) (Place, Measured, error)
	Connected(ctx context.Context, host string) bool
	PruneOutbox(ctx context.Context, botID string) error
}

var (
	remoteMu     sync.Mutex
	remoteBudget RemoteBudget
)

func SetRemoteBudget(r RemoteBudget) {
	remoteMu.Lock()
	defer remoteMu.Unlock()
	remoteBudget = r
}

func CurrentRemoteBudget() RemoteBudget {
	remoteMu.Lock()
	defer remoteMu.Unlock()
	return remoteBudget
}

func measureRemote(ctx context.Context, botID string, bySweep bool) (Measured, *Measured, error) {
	r := CurrentRemoteBudget()
	if r == nil {
		return Measured{}, nil, ErrUnavailable
	}
	at, m, err := r.Measure(ctx, botID)
	if err != nil || at.Host == "" {
		return Measured{}, nil, ErrUnavailable
	}
	return m, record(botID, at, m, bySweep), nil
}

type cacheEntry struct {
	m     Measured
	at    time.Time
	place Place
	swept *Measured
}

var (
	cacheMu    sync.Mutex
	cacheByBot = map[string]cacheEntry{}
)

func Cached(botID string) (Measured, time.Duration, bool) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	e, ok := cacheByBot[botID]
	if !ok {
		return Measured{}, 0, false
	}
	return e.m, time.Since(e.at), true
}

func cachedAt(botID string, place Place) (Measured, time.Duration, bool) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	e, ok := cacheByBot[botID]
	if !ok || e.place != place {
		return Measured{}, 0, false
	}
	return e.m, time.Since(e.at), true
}

func record(botID string, place Place, m Measured, bySweep bool) *Measured {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	var prevSwept *Measured
	if e, ok := cacheByBot[botID]; ok && e.place == place {
		prevSwept = e.swept
	}
	swept := prevSwept
	if bySweep {
		v := m
		swept = &v
	}
	cacheByBot[botID] = cacheEntry{m: m, at: time.Now(), place: place, swept: swept}
	return prevSwept
}

func clearCached(botID string) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	delete(cacheByBot, botID)
}

func placeOf(ctx context.Context, s *db.CoreStore, dataDir, botID string) (Place, bool, error) {
	var workspace, host string
	var found bool
	err := s.Read(func(q db.CoreConn) error {
		var err error
		found, err = queryOne(ctx, q, `SELECT r.workspace, p.host FROM shared_bots r
			JOIN bots b ON b.id = r.bot_id
			JOIN projects p ON p.id = b.project_id
			WHERE r.bot_id = ? AND r.profile = 'restricted'`, []any{botID}, &workspace, &host)
		return err
	})
	if err != nil {
		return Place{}, false, ErrUnavailable
	}
	if !found {
		return Place{}, false, nil
	}
	if host != localHost {
		r := CurrentRemoteBudget()
		if r == nil {
			return Place{}, false, errRemoteQuota
		}
		key, ok := r.ConnKey(ctx, host)
		if !ok {
			return Place{}, false, ErrUnavailable
		}
		return Place{Workspace: workspace, Host: host, Conn: key}, true, nil
	}
	dir, _ := outbox.DirFor(dataDir, botID)
	return Place{Workspace: workspace, Outbox: dir}, true, nil
}

func measureHere(dataDir, botID string, place Place, bySweep bool) (Measured, *Measured, bool) {
	m, err := MeasureLocal(dataDir, place.Workspace, botID)
	if err != nil {
		return Measured{}, nil, false
	}
	return m, record(botID, place, m, bySweep), true
}

type Refreshed struct {
	Now    Measured
	Before *Measured
}

func Refresh(ctx context.Context, s *db.CoreStore, dataDir, botID string) (*Refreshed, error) {
	place, ok, err := placeOf(ctx, s, dataDir, botID)
	if err != nil || !ok {
		return nil, err
	}
	if place.Host != "" {
		m, prev, err := measureRemote(ctx, botID, true)
		if err != nil {
			return nil, err
		}
		return &Refreshed{Now: m, Before: prev}, nil
	}
	m, prev, ok := measureHere(dataDir, botID, place, true)
	if !ok {
		return nil, nil
	}
	return &Refreshed{Now: m, Before: prev}, nil
}

func IsFull(ctx context.Context, s *db.CoreStore, dataDir, botID string) (bool, error) {
	place, ok, err := placeOf(ctx, s, dataDir, botID)
	if err != nil || !ok {
		return false, err
	}
	if m, age, ok := cachedAt(botID, place); ok {
		limit := RefreshEvery
		if m.Full() {
			limit = fullRecheck
		}
		if age < limit {
			return m.Full(), nil
		}
	}
	if place.Host != "" {
		m, _, err := measureRemote(ctx, botID, false)
		if err != nil {
			return false, err
		}
		return m.Full(), nil
	}
	m, _, ok := measureHere(dataDir, botID, place, false)
	if !ok {
		return false, ErrUnavailable
	}
	return m.Full(), nil
}

type NewlyFull struct {
	BotID    string
	Measured Measured
}

func Sweep(ctx context.Context, s *db.CoreStore, dataDir string) ([]NewlyFull, error) {
	type shareRow struct{ id, profile, host string }
	var rows []shareRow
	err := s.Read(func(q db.CoreConn) error {
		return queryEach(ctx, q, "SELECT r.bot_id, r.profile, p.host FROM shared_bots r "+sharedBotLive, nil, func(r *sql.Rows) error {
			var row shareRow
			if err := r.Scan(db.StrictDests(&row.id, &row.profile, &row.host)...); err != nil {
				return err
			}
			rows = append(rows, row)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	var out []NewlyFull
	for _, row := range rows {
		local := row.host == localHost
		restricted := row.profile == ProfileRestricted
		if local && !restricted {
			continue
		}
		if !local {
			rb := CurrentRemoteBudget()
			if rb == nil || !rb.Connected(ctx, row.host) {
				continue
			}
			if err := rb.PruneOutbox(ctx, row.id); err != nil {
				slog.Warn("remote share outbox retention pass failed", "bot", row.id, "host", row.host, "error", err)
			}
			if !restricted {
				continue
			}
		}
		r, err := Refresh(ctx, s, dataDir, row.id)
		if err != nil || r == nil {
			continue
		}
		if r.Now.Full() && !(r.Before != nil && r.Before.Full()) {
			out = append(out, NewlyFull{BotID: row.id, Measured: r.Now})
		}
	}
	return out, nil
}

func addSaturating(a, b uint64) uint64 {
	if a+b < a {
		return ^uint64(0)
	}
	return a + b
}
