package keepwarm

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func isoAt(t time.Time) string { return rstime.Time{Instant: t}.ISOMillis() }

func parseTS(s string) (time.Time, bool) {
	t, ok := rstime.ParseRFC3339(s)
	return t.Instant, ok
}

func (s *Service) now() string { return isoAt(s.clock.Now()) }

func (s *Service) ago(d time.Duration) string { return isoAt(s.clock.Now().Add(-d)) }

func (s *Service) exec(ctx context.Context, query string, args ...any) (int64, error) {
	var n int64
	err := db.WithWriteTx(ctx, s.db.DB(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

func (s *Service) latest(ctx context.Context, query string, args ...any) (*time.Time, error) {
	var at sql.NullString
	err := s.db.DB().QueryRowContext(ctx, query, args...).Scan(db.StrictDests(&at)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if t, ok := parseTS(at.String); at.Valid && ok {
		return &t, nil
	}
	return nil, nil
}

func (s *Service) exists(ctx context.Context, query string, args ...any) (bool, error) {
	var found bool
	err := s.db.DB().QueryRowContext(ctx, query, args...).Scan(db.StrictDests(&found)...)
	return found, err
}

func (s *Service) SkipSince(ctx context.Context, botID string) (*time.Time, error) {
	return s.latest(ctx, "SELECT since FROM keep_warm_skip WHERE bot_id = ?", botID)
}

func (s *Service) SetSkip(ctx context.Context, botID string, skip bool) (bool, error) {
	var n int64
	var err error
	if skip {
		n, err = s.exec(ctx, "INSERT INTO keep_warm_skip (bot_id, since) VALUES (?, ?) ON CONFLICT(bot_id) DO NOTHING", botID, s.now())
	} else {
		n, err = s.exec(ctx, "DELETE FROM keep_warm_skip WHERE bot_id = ?", botID)
	}
	return n > 0, err
}

func (s *Service) ClaimWarmCompact(ctx context.Context, botID, anchor, runID string, ageMin int64) (bool, error) {
	n, err := s.exec(ctx, `INSERT INTO primary_cache_actions (bot_id, anchor, kind, run_id, status, age_min, claimed_at)
VALUES (?, ?, 'warm_compact', ?, 'claimed', ?, ?) ON CONFLICT(bot_id, anchor, kind) DO NOTHING`, botID, anchor, runID, ageMin, s.now())
	return n == 1, err
}

func (s *Service) SettleWarmCompact(ctx context.Context, botID, anchor string) error {
	_, err := s.exec(ctx, "UPDATE primary_cache_actions SET status = 'done', done_at = ? WHERE bot_id = ? AND anchor = ? AND kind = 'warm_compact'", s.now(), botID, anchor)
	return err
}

func (s *Service) ReleaseWarmCompact(ctx context.Context, botID, anchor string) error {
	_, err := s.exec(ctx, "DELETE FROM primary_cache_actions WHERE bot_id = ? AND anchor = ? AND kind = 'warm_compact' AND status = 'claimed'", botID, anchor)
	return err
}

func (s *Service) LastWarmCompactAt(ctx context.Context, botID string) (*time.Time, error) {
	return s.latest(ctx, "SELECT MAX(COALESCE(done_at, claimed_at)) FROM primary_cache_actions WHERE bot_id = ? AND kind = 'warm_compact'", botID)
}

func (s *Service) markNoteWritten(ctx context.Context, botID, anchor string) error {
	_, err := s.exec(ctx, "UPDATE primary_cache_actions SET note_written = 1 WHERE bot_id = ? AND anchor = ? AND kind = 'warm_compact'", botID, anchor)
	return err
}

func (s *Service) hasWarmCompactNote(ctx context.Context, bot db.Bot, anchor string, ageMin int64) (bool, error) {
	return s.exists(ctx, `SELECT EXISTS(SELECT 1 FROM messages m JOIN conversations c ON c.id = m.conversation_id
WHERE c.bot_id = ? AND m.role = 'system' AND (m.id = ? OR (substr(m.content, 1, length(?)) = ? AND m.created_at >= ?)))`,
		bot.ID, WarmCompactNoteID(bot.ID, anchor), noteFor(bot, ageMin), noteFor(bot, ageMin), anchor)
}

type pendingNote struct {
	anchor string
	ageMin int64
}

func (s *Service) pendingNotes(ctx context.Context, botID string) ([]pendingNote, error) {
	rows, err := s.db.DB().QueryContext(ctx, `SELECT anchor, age_min FROM primary_cache_actions
WHERE bot_id = ? AND kind = 'warm_compact' AND status = 'done' AND note_written = 0 ORDER BY claimed_at`, botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pendingNote
	for rows.Next() {
		var n pendingNote
		if err := rows.Scan(db.StrictDests(&n.anchor, &n.ageMin)...); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Service) runTimes(ctx context.Context, query string, args ...any) (map[string]string, error) {
	rows, err := s.db.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, at string
		if err := rows.Scan(db.StrictDests(&id, &at)...); err != nil {
			return nil, err
		}
		out[id] = at
	}
	return out, rows.Err()
}

func (s *Service) RearmWindows(ctx context.Context) (int, error) {
	kw := db.KeepWarmCridSQL("t.client_request_id")
	open, err := s.runTimes(ctx, `SELECT DISTINCT t.run_id, '' FROM turns t JOIN runs r ON r.id = t.run_id
WHERE r.state IN ('starting','running') AND `+kw+`
AND (t.status = 'in_flight' OR (t.status IN ('completed','completed_fallback') AND t.completed_at >= ?))`, s.ago(WindowMin+WindowGrace))
	if err != nil {
		return 0, err
	}
	for runID := range open {
		s.windows.Open(runID)
	}
	replied, err := s.runTimes(ctx, `SELECT t.run_id, MAX(t.completed_at) FROM turns t JOIN runs r ON r.id = t.run_id
WHERE r.state IN ('starting','running') AND `+kw+`
AND t.status IN ('completed','completed_fallback') AND t.completed_at >= ? GROUP BY t.run_id`, s.ago(WindowGrace+WindowEcho))
	if err != nil {
		return 0, err
	}
	compacts, err := s.runTimes(ctx, `SELECT a.run_id, MAX(COALESCE(a.done_at, a.claimed_at)) FROM primary_cache_actions a JOIN runs r ON r.id = a.run_id
WHERE r.state IN ('starting','running') AND a.kind = 'warm_compact' AND COALESCE(a.done_at, a.claimed_at) >= ? GROUP BY a.run_id`, s.ago(WindowMax+WindowEcho))
	if err != nil {
		return 0, err
	}
	now := s.clock.Now()
	since := func(at string) (time.Duration, bool) {
		t, ok := parseTS(at)
		return max(now.Sub(t), 0), ok
	}
	restored := map[string]window{}
	keepLatest := func(runID string, w window) {
		if cur, ok := restored[runID]; !ok || w.end() > cur.end() {
			restored[runID] = w
		}
	}
	for runID, at := range replied {
		if d, ok := since(at); ok {
			keepLatest(runID, s.windows.restored(d+WindowMin, &d))
		}
	}
	for runID, at := range compacts {
		if d, ok := since(at); ok {
			keepLatest(runID, s.windows.restored(d, nil))
		}
	}
	for runID := range open {
		delete(restored, runID)
	}
	s.windows.put(restored)
	return len(open), nil
}
