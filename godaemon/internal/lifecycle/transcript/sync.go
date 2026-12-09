package transcript

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type Synced struct {
	Unavailable bool
	Imported    int
	Pending     *string
}

func IsTranscriptRun(bot BotRow, run RunRow) bool {
	switch bot.Kind {
	case "grok", "agy", "claude":
	default:
		return false
	}
	return run.Adopted != 0 && bot.InjectHooks == 0 && run.State == "running"
}

func (e Env) loadRun(ctx context.Context, runID string) (RunRow, BotRow, bool, error) {
	var run RunRow
	var bot BotRow
	var okRun, okBot bool
	err := e.Store.Read(func(q db.CoreConn) error {
		var err error
		if run, okRun, err = RunByID(ctx, q, runID); err != nil || !okRun {
			return err
		}
		bot, okBot, err = BotByID(ctx, q, run.BotID)
		return err
	})
	return run, bot, okRun && okBot, err
}

func (e Env) SyncGrok(ctx context.Context, runID string, site Site, grokHome string, panePIDs func(context.Context, RunRow) ([]int32, error)) (Synced, error) {
	run, bot, ok, err := e.loadRun(ctx, runID)
	if err != nil || !ok || !IsTranscriptRun(bot, run) {
		return Synced{Unavailable: true}, err
	}
	sid, ok, err := e.grokSessionFor(ctx, bot, run, site, grokHome, panePIDs)
	if err != nil || !ok {
		return Synced{Unavailable: true}, err
	}
	if err := e.Sink.ConsumeResume(ctx, bot, run, sid); err != nil {
		return Synced{}, err
	}
	body, found, err := ReadHistory(ctx, site, grokHome, sid)
	if err != nil {
		return Synced{}, err
	}
	if !found {
		return Synced{Unavailable: true}, nil
	}
	return e.syncExchanges(ctx, bot, run, site.Host, sid, ParseChatHistory(body))
}

func (e Env) grokSessionFor(ctx context.Context, bot BotRow, run RunRow, site Site, grokHome string, panePIDs func(context.Context, RunRow) ([]int32, error)) (string, bool, error) {
	var known *string
	if run.NativeSessionID != nil && ValidSessionID(*run.NativeSessionID) {
		known = run.NativeSessionID
	}
	active, err := ReadActive(ctx, site, grokHome)
	if err != nil {
		return "", false, err
	}
	if known != nil {
		for _, s := range active {
			if s.SessionID == *known {
				return *known, true, nil
			}
		}
	}
	if run.PaneID == nil {
		return derefOr(known), known != nil, nil
	}
	pids, err := panePIDs(ctx, run)
	if err != nil {
		return "", false, err
	}
	taken, cwd, err := e.sessionInputs(ctx, bot, run)
	if err != nil {
		return "", false, err
	}
	picked, ok := PickSession(active, pids, cwd, taken)
	if ok && (known == nil || *known != picked) {
		if err := e.Store.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, `UPDATE runs SET native_session_id = ? WHERE id = ?`, picked, run.ID)
			return err
		}); err != nil {
			return "", false, err
		}
	}
	if ok {
		return picked, true, nil
	}
	return derefOr(known), known != nil, nil
}

func derefOr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (e Env) sessionInputs(ctx context.Context, bot BotRow, run RunRow) (map[string]bool, *string, error) {
	taken := map[string]bool{}
	var cwd *string
	err := e.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT native_session_id FROM runs WHERE state = 'running' AND id <> ? AND native_session_id IS NOT NULL`, run.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var sid string
			if err := rows.Scan(&sid); err != nil {
				rows.Close()
				return err
			}
			taken[sid] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if bot.Cwd != nil && strings.TrimSpace(*bot.Cwd) != "" {
			cwd = bot.Cwd
			return nil
		}
		_, err = queryOne(ctx, q, `SELECT path FROM projects WHERE id = ?`, []any{bot.ProjectID}, &cwd)
		return err
	})
	return taken, cwd, err
}

func (e Env) syncExchanges(ctx context.Context, bot BotRow, run RunRow, host, sid string, exchanges []Exchange) (Synced, error) {
	var pending *string
	if n := len(exchanges); n > 0 && !exchanges[n-1].Closed {
		p := exchanges[n-1].Prompt
		pending = &p
	}
	done := map[string]bool{}
	lastClosed := -1
	for i, ex := range exchanges {
		if ex.Closed {
			lastClosed = i
		}
	}
	if err := e.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT native_turn_id FROM turns WHERE native_session_id = ? AND native_turn_id IS NOT NULL`, sid)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			done[k] = true
		}
		return rows.Err()
	}); err != nil {
		return Synced{}, err
	}
	imported := 0
	for i, ex := range exchanges {
		if !ex.Closed {
			continue
		}
		key := ex.Key()
		if done[key] {
			same, err := e.recordedPromptMatches(ctx, sid, key, ex.Prompt)
			if err != nil {
				return Synced{}, err
			}
			if same {
				continue
			}
			key = "q" + ShortHash([]byte(strings.TrimSpace(ex.Prompt)))
			if done[key] {
				continue
			}
		}
		ok, err := e.importExchange(ctx, bot, run, host, sid, ex, key, i == lastClosed, false)
		if err != nil {
			return Synced{}, err
		}
		if ok {
			imported++
			done[key] = true
		}
	}
	return Synced{Imported: imported, Pending: pending}, nil
}

func (e Env) recordedPromptMatches(ctx context.Context, sid, key, prompt string) (bool, error) {
	var stored string
	var ok bool
	err := e.Store.Read(func(q db.CoreConn) error {
		var err error
		ok, err = queryOne(ctx, q, `SELECT m.content FROM messages m JOIN turns t ON t.id = m.turn_id
			WHERE t.native_session_id = ? AND t.native_turn_id = ? AND m.role = 'user'
			ORDER BY m.created_at, m.rowid LIMIT 1`, []any{sid, key}, &stored)
		return err
	})
	return ok && strings.TrimSpace(stored) == strings.TrimSpace(prompt), err
}
