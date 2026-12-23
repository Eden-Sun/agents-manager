package buildcounts

import (
	"context"
	"database/sql"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	sqlReapExpiredHeld = "DELETE FROM build_slots WHERE status = 'held' AND expires_at <= ?"
	sqlStatusRows      = "SELECT holder, status, bot_id, purpose, host, since, last_seen, expires_at FROM build_slots ORDER BY since"
)

var SlotLock sync.Mutex

type Snapshotter struct {
	Store   *db.CoreStore
	Lock    sync.Locker
	Config  func() Build
	DataDir string
	Home    string
	HasHome bool
}

func New(store *db.CoreStore, dataDir, configPath, home string, hasHome bool) *Snapshotter {
	return &Snapshotter{Store: store, Lock: &SlotLock, Config: ConfigAt(configPath).Fresh, DataDir: dataDir, Home: home, HasHome: hasHome}
}

func NewShadow(store *db.CoreStore, dataDir, configPath, home string, hasHome bool) *Snapshotter {
	return New(store, dataDir, configPath, home, hasHome)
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
	}, nil
}

func (s *Snapshotter) Enrich(v map[string]any) {
	var active, waiting uint64
	slots, _ := v["slots"].([]any)
	for _, sl := range slots {
		m, _ := sl.(map[string]any)
		switch m["status"] {
		case "held":
			active++
		case "waiting":
			waiting++
		}
	}
	v["total_active"] = active
	v["total_waiting"] = waiting
}

func (s *Snapshotter) Snapshot(ctx context.Context) (map[string]any, error) {
	v, err := s.Status(ctx)
	if err != nil {
		return nil, err
	}
	s.Enrich(v)
	return v, nil
}
