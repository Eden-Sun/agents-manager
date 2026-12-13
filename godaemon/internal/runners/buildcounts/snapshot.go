package buildcounts

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const (
	CacheFor   = 5 * time.Second
	ProbeLimit = 2 * time.Second
	probeGrace = 500 * time.Millisecond

	sqlReapExpiredHeld = "DELETE FROM build_slots WHERE status = 'held' AND expires_at <= ?"
	sqlStatusRows      = "SELECT holder, status, bot_id, purpose, host, since, last_seen, expires_at FROM build_slots ORDER BY since"
)

type Probe func(t remotecargo.BuildTarget, dataDir string) (uint64, uint64, error)

var slotCounts = remotecargo.SlotCounts

func SSHProbe(t remotecargo.BuildTarget, dataDir string) (uint64, uint64, error) {
	return slotCounts(t, dataDir, ProbeLimit)
}

var errShadowProbe = errors.New("shadow 不對建置主機數名額")

func ShadowProbe(remotecargo.BuildTarget, string) (uint64, uint64, error) {
	return 0, 0, errShadowProbe
}

var SlotLock sync.Mutex

type Snapshotter struct {
	Store   *db.CoreStore
	Lock    sync.Locker
	Config  func() Build
	DataDir string
	Home    string
	HasHome bool
	Probe   Probe
}

func New(store *db.CoreStore, dataDir, configPath, home string, hasHome bool) *Snapshotter {
	return &Snapshotter{Store: store, Lock: &SlotLock, Config: ConfigAt(configPath).Fresh, DataDir: dataDir, Home: home, HasHome: hasHome, Probe: SSHProbe}
}

func NewShadow(store *db.CoreStore, dataDir, configPath, home string, hasHome bool) *Snapshotter {
	s := New(store, dataDir, configPath, home, hasHome)
	s.Probe = ShadowProbe
	return s
}

type counts struct{ active, waiting uint64 }

type cached struct {
	at time.Time
	c  *counts
}

var (
	now   = time.Now
	after = time.After
)

var (
	cacheMu sync.Mutex
	cache   = map[string]cached{}
)

func cacheKey(t remotecargo.BuildTarget) string {
	return t.Label() + "|" + t.RemoteRoot()
}

func countsOf(t remotecargo.BuildTarget, dataDir string, probe Probe) *counts {
	key := cacheKey(t)
	cacheMu.Lock()
	hit, ok := cache[key]
	cacheMu.Unlock()
	if ok && now().Sub(hit.at) < CacheFor {
		return hit.c
	}
	done := make(chan *counts, 1)
	go func() {
		defer gosafe.Recover("buildcounts.countsOf")
		a, w, err := probe(t, dataDir)
		if err != nil {
			done <- nil
			return
		}
		done <- &counts{a, w}
	}()
	var c *counts
	select {
	case c = <-done:
	case <-after(ProbeLimit + probeGrace):
	}
	cacheMu.Lock()
	cache[key] = cached{at: now(), c: c}
	cacheMu.Unlock()
	return c
}

func nullable(s sql.NullString) any {
	if !s.Valid {
		return nil
	}
	return s.String
}

func (s *Snapshotter) Status(ctx context.Context) (map[string]any, error) {
	s.Lock.Lock()
	err := s.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlReapExpiredHeld, db.Now())
		return err
	})
	s.Lock.Unlock()
	if err != nil {
		return nil, err
	}
	cfg := s.Config()
	slots := []any{}
	err = s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlStatusRows)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var holder, status, host, since, lastSeen string
			var botID, purpose, expiresAt sql.NullString
			if err := rows.Scan(db.StrictDests(&holder, &status, &botID, &purpose, &host, &since, &lastSeen, &expiresAt)...); err != nil {
				return err
			}
			slots = append(slots, map[string]any{
				"holder": holder, "status": status, "bot_id": nullable(botID), "purpose": nullable(purpose), "host": host,
				"since": since, "last_seen": lastSeen, "expires_at": nullable(expiresAt),
			})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	active := 0
	for _, sl := range slots {
		if sl.(map[string]any)["status"] == "held" {
			active++
		}
	}
	return map[string]any{
		"max_concurrent": cfg.EffectiveMaxConcurrent(),
		"cargo_jobs":     cfg.CargoJobs,
		"test_threads":   cfg.EffectiveTestThreads(),
		"lease_ttl_secs": cfg.LeaseTTLSecs,
		"active":         active,
		"slots":          slots,
		"remote":         s.remoteJSON(cfg.Remote),
	}, nil
}

func (s *Snapshotter) enabledTargets(r remotecargo.BuildRemote) []remotecargo.BuildTarget {
	if !r.Enabled {
		return nil
	}
	return r.Targets()
}

func (s *Snapshotter) remoteJSON(r remotecargo.BuildRemote) map[string]any {
	hosts := []any{}
	for _, t := range s.enabledTargets(r) {
		target := t.Label()
		row := map[string]any{"target": target, "local": t.IsLocal(), "remote_reachable": nil, "checked_at": nil, "reason": nil}
		if h, ok := remotecargo.ReadHealth(s.DataDir, target); ok {
			row["remote_reachable"] = h.Reachable
			row["checked_at"] = h.CheckedAt
			if h.Reason != nil {
				row["reason"] = *h.Reason
			}
		}
		hosts = append(hosts, row)
	}
	out := map[string]any{"enabled": r.Enabled, "target": nil, "remote_reachable": nil, "checked_at": nil, "reason": nil, "hosts": hosts}
	if len(hosts) > 0 {
		first := hosts[0].(map[string]any)
		for _, k := range []string{"target", "remote_reachable", "checked_at", "reason"} {
			out[k] = first[k]
		}
	}
	return out
}

func (s *Snapshotter) Enrich(v map[string]any) {
	cfg := s.Config()
	targets := s.enabledTargets(cfg.Remote)
	localPool := false
	if s.HasHome {
		_, _, localPool = cfg.sameMachineSlotPool(cfg.EffectiveMaxConcurrent(), s.Home)
	}
	results := make([]*counts, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func() {
			defer gosafe.Recover("buildcounts.Snapshotter.Enrich")
			defer wg.Done()
			results[i] = countsOf(t, s.DataDir, s.Probe)
		}()
	}
	wg.Wait()
	var localActive, localWaiting uint64
	slots, _ := v["slots"].([]any)
	for _, sl := range slots {
		m, _ := sl.(map[string]any)
		switch m["status"] {
		case "held":
			localActive++
		case "waiting":
			localWaiting++
		}
	}
	totalActive, totalWaiting := localActive, localWaiting
	poolSeen := false
	remote, _ := v["remote"].(map[string]any)
	hosts, _ := remote["hosts"].([]any)
	for i := 0; i < len(hosts) && i < len(targets); i++ {
		row, _ := hosts[i].(map[string]any)
		h := targets[i]
		if row == nil || row["target"] != h.Label() {
			continue
		}
		shared := localPool && isSameMachine(h.Host()) && !poolSeen
		poolSeen = poolSeen || isSameMachine(h.Host())
		c := results[i]
		if c == nil {
			row["active"], row["waiting"] = nil, nil
			continue
		}
		a := c.active
		if shared {
			a = max(a, localActive) - localActive
		}
		row["active"], row["waiting"] = a, c.waiting
		totalActive += a
		totalWaiting += c.waiting
	}
	v["remote_runs"] = remotecargo.ListRemoteRuns(s.DataDir)
	v["total_active"] = totalActive
	v["total_waiting"] = totalWaiting
}

func (s *Snapshotter) Snapshot(ctx context.Context) (map[string]any, error) {
	v, err := s.Status(ctx)
	if err != nil {
		return nil, err
	}
	s.Enrich(v)
	return v, nil
}
