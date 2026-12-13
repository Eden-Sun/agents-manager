package remotepurge

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	LocalHost = "local"
	PollEvery = 5 * time.Minute
	PerSweep  = 100

	defaultPurgeError = "purge failed"
	runStillActive    = "run_still_active"

	sqlPending = `SELECT r.bot_id FROM remote_bot_dir_purges r
           JOIN bots b ON b.id = r.bot_id
           JOIN projects p ON p.id = b.project_id
          WHERE r.host = ?
            AND r.purged_at IS NULL
            AND b.deleted_at IS NOT NULL
            AND p.handed_off_to IS NULL
            AND (? = 0 OR r.next_attempt_at IS NULL OR r.next_attempt_at <= ?)
          ORDER BY (r.next_attempt_at IS NOT NULL), r.next_attempt_at, r.bot_id
          LIMIT ?`

	sqlRecordOK = `INSERT INTO remote_bot_dir_purges (bot_id, host, purged_at, attempts, last_error, next_attempt_at, updated_at)
             VALUES (?, ?, ?, 0, NULL, NULL, ?)
             ON CONFLICT(bot_id, host) DO UPDATE SET purged_at = excluded.purged_at, last_error = NULL,
               next_attempt_at = NULL, updated_at = excluded.updated_at`

	sqlRecordFailed = `INSERT INTO remote_bot_dir_purges (bot_id, host, purged_at, attempts, last_error, next_attempt_at, updated_at)
             VALUES (?, ?, NULL, 1, ?, ?, ?)
             ON CONFLICT(bot_id, host) DO UPDATE SET attempts = attempts + 1, last_error = excluded.last_error,
               next_attempt_at = excluded.next_attempt_at, updated_at = excluded.updated_at
             WHERE purged_at IS NULL`
)

func Pending(ctx context.Context, q db.CoreConn, host string, dueOnly bool) ([]string, error) {
	due := 0
	if dueOnly {
		due = 1
	}
	rows, err := q.QueryContext(ctx, sqlPending, host, due, db.Now(), PerSweep)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(db.StrictDests(&id)...); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func Record(ctx context.Context, store *db.CoreStore, bot ports.BotID, host ports.HostID, ok bool, reason string) {
	now := db.Now()
	err := store.Write(ctx, func(q db.CoreConn) error {
		if ok {
			_, err := q.ExecContext(ctx, sqlRecordOK, bot, host, now, now)
			return err
		}
		if reason == "" {
			reason = defaultPurgeError
		}
		_, err := q.ExecContext(ctx, sqlRecordFailed, bot, host, reason, db.IsoIn(int64(PollEvery/time.Second)), now)
		return err
	})
	if err != nil {
		slog.Warn("could not record the remote bot dir purge result; it will be re-derived", "bot", bot, "host", host, "error", err)
	}
}

type Hosts interface {
	IsSharedHost(ctx context.Context, host ports.HostID) bool
	ConnectedRemoteHosts(ctx context.Context) []ports.HostID
}

type TrashGC interface {
	GCHost(ctx context.Context, host ports.HostID)
}

type Purger interface {
	PurgeBotDir(ctx context.Context, bot ports.BotID, host ports.HostID) bool
}

type Deps struct {
	Store  *db.CoreStore
	Locks  ports.BotLock
	Hosts  Hosts
	Trash  TrashGC
	Purger Purger
	Clock  ports.Clock
}

type Sweeper struct {
	d            Deps
	afterPending func(host string)
}

func New(d Deps) *Sweeper {
	return &Sweeper{d: d}
}

func (s *Sweeper) Sweep(ctx context.Context, host ports.HostID) (purged, kept int) {
	return s.sweep(ctx, host, false)
}

func (s *Sweeper) SweepDue(ctx context.Context, host ports.HostID) (purged, kept int) {
	return s.sweep(ctx, host, true)
}

func (s *Sweeper) sweep(ctx context.Context, host ports.HostID, dueOnly bool) (purged, kept int) {
	if host == LocalHost {
		return 0, 0
	}
	if s.d.Hosts.IsSharedHost(ctx, host) {
		slog.Debug("shared-session host: remote bot directories and trash left alone", "host", host)
		return 0, 0
	}
	s.d.Trash.GCHost(ctx, host)
	var ids []string
	err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		ids, err = Pending(ctx, q, host, dueOnly)
		return err
	})
	if err != nil {
		slog.Warn("could not read which deleted bots still owe a remote directory purge; nothing removed", "host", host, "error", err)
		return 0, 0
	}
	if s.afterPending != nil {
		s.afterPending(host)
	}
	for _, id := range ids {
		switch s.one(ctx, host, id) {
		case outcomePurged:
			purged++
		case outcomeKept:
			kept++
		case outcomeSkipped:
		}
	}
	if purged+kept > 0 {
		slog.Info("swept remote directories of deleted bots", "host", host, "purged", purged, "kept", kept)
	}
	return purged, kept
}

type outcome int

const (
	outcomeSkipped outcome = iota
	outcomePurged
	outcomeKept
)

func (s *Sweeper) one(ctx context.Context, host ports.HostID, id string) outcome {
	guard, ok := s.d.Locks.TryLockBot(id)
	if !ok {
		slog.Debug("bot lock is busy; leaving its remote directory for the next sweep", "host", host, "bot", id)
		return outcomeKept
	}
	defer guard.Unlock()
	var bot *db.Bot
	err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	switch {
	case err != nil:
		slog.Warn("could not re-read whether a bot is still deleted; leaving its directory", "bot", id, "host", host, "error", err)
		return outcomeKept
	case bot == nil:
		return outcomeKept
	case bot.DeletedAt == nil:
		slog.Info("the bot was restored while this sweep was running; leaving its directory alone", "bot", id, "host", host)
		return outcomeSkipped
	}
	var project *db.Project
	err = s.d.Store.Read(func(q db.CoreConn) (err error) {
		project, err = db.ProjectByID(ctx, q, bot.ProjectID)
		return err
	})
	if err != nil {
		slog.Warn("could not re-read project handoff; leaving its remote directory", "bot", id, "host", host, "error", err)
		return outcomeKept
	}
	if project == nil || project.HandedOffTo != nil {
		slog.Debug("project was handed off or removed while the sweep was running; leaving its directory alone", "bot", id, "host", host)
		return outcomeKept
	}
	var run *db.Run
	err = s.d.Store.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, id)
		return err
	})
	if err != nil {
		slog.Warn("could not read whether a deleted remote bot still has a live run; leaving its directory", "bot", id, "host", host, "error", err)
		return outcomeKept
	}
	if run != nil {
		Record(ctx, s.d.Store, id, host, false, runStillActive)
		return outcomeKept
	}
	if s.d.Purger.PurgeBotDir(ctx, id, host) {
		return outcomePurged
	}
	return outcomeKept
}

func (s *Sweeper) SweepConnectedHosts(ctx context.Context) {
	var wg sync.WaitGroup
	for _, host := range s.d.Hosts.ConnectedRemoteHosts(ctx) {
		if host == LocalHost {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					slog.Warn("remote directory sweep task failed", "host", host, "error", r)
				}
			}()
			s.SweepDue(ctx, host)
		}()
	}
	wg.Wait()
}

func (s *Sweeper) Run(ctx context.Context) {
	for {
		if s.d.Clock.Sleep(ctx, PollEvery) != nil {
			return
		}
		s.SweepConnectedHosts(ctx)
	}
}

const sweepTaskName = "remote purge sweep"

type Spawner interface {
	SpawnNamed(name string, run func(ctx context.Context))
}

func (s *Sweeper) SpawnSweep(ctx context.Context, spawn Spawner, host ports.HostID) {
	if ctx.Err() != nil {
		return
	}
	spawn.SpawnNamed(sweepTaskName, func(ctx context.Context) {
		s.Sweep(ctx, host)
	})
}
