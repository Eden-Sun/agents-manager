package spawnhints

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	MaxAge     = 10 * time.Minute
	ClaimGrace = 2 * time.Minute
)

var ErrPaneHeld = errors.New("pane is held by another live bot")

type Sessions interface {
	SessionForHost(ctx context.Context, host ports.HostID) (ports.SessionID, bool)
}

type Store struct {
	DB       *db.CoreStore
	Clock    ports.Clock
	Sessions Sessions
}

func (s Store) ago(d time.Duration) string {
	return rstime.Time{Instant: s.Clock.Now().Add(-d)}.ISOMillis()
}

func (s Store) botHost(ctx context.Context, bot ports.BotID) (host string, err error) {
	err = s.DB.Read(func(q db.CoreConn) error {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	return host, err
}

func (s Store) exec(ctx context.Context, query string, args ...any) error {
	return s.DB.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, query, args...)
		return err
	})
}

func (s Store) pairs(ctx context.Context, query string, args ...any) (map[string]ports.BotID, error) {
	out := map[string]ports.BotID{}
	err := s.DB.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pane, bot string
			if err := rows.Scan(db.StrictDests(&pane, &bot)...); err != nil {
				return err
			}
			out[pane] = bot
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s Store) Record(ctx context.Context, bot ports.BotID, pane string) error {
	host, err := s.botHost(ctx, bot)
	if err != nil {
		return err
	}
	return s.exec(ctx, "INSERT INTO spawn_hints (pane_id, host, bot_id, created_at) VALUES (?,?,?,?)\n"+
		"         ON CONFLICT(host, pane_id) DO UPDATE SET bot_id=excluded.bot_id, created_at=excluded.created_at",
		pane, host, bot, s.ago(0))
}

func (s Store) ForHost(ctx context.Context, host ports.HostID) (map[string]ports.BotID, error) {
	return s.pairs(ctx, "SELECT pane_id, bot_id FROM spawn_hints WHERE host = ? AND created_at >= ?", host, s.ago(MaxAge))
}

func (s Store) Consume(ctx context.Context, host ports.HostID, pane string) {
	_ = s.exec(ctx, "DELETE FROM spawn_hints WHERE host = ? AND pane_id = ?", host, pane)
}

func (s Store) PruneStale(ctx context.Context) {
	_ = s.exec(ctx, "DELETE FROM spawn_hints WHERE created_at < ?", s.ago(MaxAge))
}

func (s Store) Claim(ctx context.Context, bot ports.BotID, pane string) error {
	var run *db.Run
	if err := s.DB.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, bot)
		return err
	}); err != nil {
		return err
	}
	runID := ""
	if run != nil {
		runID = run.ID
	}
	return s.ClaimForRun(ctx, bot, runID, pane)
}

func (s Store) ClaimForRun(ctx context.Context, bot ports.BotID, runID ports.RunID, pane string) error {
	host, err := s.botHost(ctx, bot)
	if err != nil {
		return err
	}
	session, ok := s.Sessions.SessionForHost(ctx, host)
	if !ok || strings.TrimSpace(session) == "" {
		return errors.New("claim has no current host session evidence")
	}
	var run *string
	if runID != "" {
		run = &runID
	}
	young := s.ago(ClaimGrace)
	return s.DB.Write(ctx, func(q db.CoreConn) error {
		if err := refuseHeldPane(ctx, q, bot, host, session, pane, young); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, "INSERT INTO spawn_claims (pane_id, host, bot_id, created_at, parent_run_id, herdr_session) VALUES (?,?,?,?,?,?)\n"+
			"         ON CONFLICT(host, herdr_session, pane_id) DO UPDATE SET bot_id=excluded.bot_id, created_at=excluded.created_at,\n"+
			"            parent_run_id=excluded.parent_run_id, herdr_session=excluded.herdr_session",
			pane, host, bot, s.ago(0), run, session)
		return err
	})
}

func refuseHeldPane(ctx context.Context, q db.CoreConn, bot ports.BotID, host ports.HostID, session ports.SessionID, pane, young string) error {
	runs, err := db.ActiveRunsForPane(ctx, q, host, pane, session, session)
	if err != nil {
		return err
	}
	occupiedByBot := false
	for _, r := range runs {
		if r.BotID == bot {
			occupiedByBot = true
			continue
		}
		parent, err := parentOf(ctx, q, r.BotID)
		if err != nil {
			return err
		}
		if parent == bot {
			occupiedByBot = true
			continue
		}
		live, err := liveBot(ctx, q, r.BotID)
		if err != nil {
			return err
		}
		if live {
			return ErrPaneHeld
		}
	}
	owner, created, claimed, err := claimOwner(ctx, q, host, session, pane)
	if err != nil || !claimed || owner == bot || occupiedByBot {
		return err
	}
	live, err := liveBot(ctx, q, owner)
	if err != nil || !live {
		return err
	}
	if created >= young {
		return ErrPaneHeld
	}
	return nil
}

func claimOwner(ctx context.Context, q db.CoreConn, host ports.HostID, session ports.SessionID, pane string) (owner, created string, claimed bool, err error) {
	rows, err := q.QueryContext(ctx, "SELECT bot_id, created_at FROM spawn_claims WHERE host = ? AND herdr_session = ? AND pane_id = ?", host, session, pane)
	if err != nil {
		return "", "", false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", "", false, rows.Err()
	}
	if err := rows.Scan(db.StrictDests(&owner, &created)...); err != nil {
		return "", "", false, err
	}
	return owner, created, true, rows.Err()
}

func parentOf(ctx context.Context, q db.CoreConn, bot ports.BotID) (string, error) {
	rows, err := q.QueryContext(ctx, "SELECT COALESCE(parent_bot_id, '') FROM bots WHERE id = ?", bot)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", rows.Err()
	}
	var parent string
	if err := rows.Scan(db.StrictDests(&parent)...); err != nil {
		return "", err
	}
	return parent, rows.Err()
}

func liveBot(ctx context.Context, q db.CoreConn, bot ports.BotID) (bool, error) {
	rows, err := q.QueryContext(ctx, "SELECT 1 FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ? AND b.deleted_at IS NULL AND p.deleted_at IS NULL", bot)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	return rows.Next(), rows.Err()
}

func (s Store) ClaimsForHost(ctx context.Context, host ports.HostID) (map[string]ports.BotID, error) {
	session, ok := s.Sessions.SessionForHost(ctx, host)
	if !ok {
		return map[string]ports.BotID{}, nil
	}
	return s.ClaimsForSession(ctx, host, session)
}

func (s Store) ClaimsForSession(ctx context.Context, host ports.HostID, session ports.SessionID) (map[string]ports.BotID, error) {
	if strings.TrimSpace(session) == "" {
		return map[string]ports.BotID{}, nil
	}
	return s.pairs(ctx, "SELECT c.pane_id, c.bot_id FROM spawn_claims c\n"+
		"         JOIN bots b ON b.id=c.bot_id JOIN projects p ON p.id=b.project_id\n"+
		"         WHERE c.host=? AND p.host=c.host AND b.deleted_at IS NULL AND p.deleted_at IS NULL\n"+
		"           AND c.herdr_session=?", host, session)
}

func (s Store) PruneDeadClaims(ctx context.Context, host ports.HostID, session ports.SessionID, livePanes []string) {
	s.PruneDeadClaimsBefore(ctx, host, session, livePanes, s.ago(ClaimGrace))
}

func (s Store) PruneDeadClaimsBefore(ctx context.Context, host ports.HostID, session ports.SessionID, livePanes []string, young string) {
	if len(livePanes) == 0 {
		return
	}
	var panes []string
	if err := s.DB.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT pane_id FROM spawn_claims WHERE host = ? AND herdr_session = ? AND created_at < ?", host, session, young)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pane string
			if err := rows.Scan(db.StrictDests(&pane)...); err != nil {
				return err
			}
			panes = append(panes, pane)
		}
		return rows.Err()
	}); err != nil {
		return
	}
	for _, pane := range panes {
		if !slices.Contains(livePanes, pane) {
			_ = s.exec(ctx, "DELETE FROM spawn_claims WHERE host = ? AND herdr_session = ? AND pane_id = ?", host, session, pane)
		}
	}
}
