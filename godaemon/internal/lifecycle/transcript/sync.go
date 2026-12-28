package transcript

import (
	"context"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

type Synced struct {
	Unavailable bool
	Imported    int
	Pending     *string
}

func IsTranscriptRun(bot BotRow, run RunRow) bool {
	switch kinds.Harness(bot.Kind) {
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

func (e Env) Sync(ctx context.Context, runID string) (Synced, error) {
	run, bot, ok, err := e.loadRun(ctx, runID)
	if err != nil || !ok || !IsTranscriptRun(bot, run) {
		return Synced{Unavailable: true}, err
	}
	site, ok, err := e.H.SiteFor(ctx, bot, run)
	if err != nil || !ok {
		return Synced{Unavailable: true}, err
	}
	switch kinds.Harness(bot.Kind) {
	case "agy":
		return e.syncAgy(ctx, bot, run, site)
	case "claude":
		return e.syncClaude(ctx, bot, run, site)
	default:
		return e.syncGrok(ctx, bot, run, site)
	}
}

func (e Env) syncGrok(ctx context.Context, bot BotRow, run RunRow, site Site) (Synced, error) {
	grokHome, err := e.H.GrokHome(ctx, bot)
	if err != nil {
		return Synced{}, err
	}
	sid, ok, err := e.grokSessionFor(ctx, bot, run, site, grokHome)
	if err != nil || !ok {
		return Synced{Unavailable: true}, err
	}
	if err := e.H.ConsumeResume(ctx, bot, run, sid); err != nil {
		return Synced{}, err
	}
	body, found, err := ReadHistory(ctx, site, grokHome, sid)
	if err != nil {
		return Synced{}, err
	}
	if !found {
		return Synced{Unavailable: true}, nil
	}
	return e.syncExchanges(ctx, bot, run, site.Host, sid, ParseChatHistory(body), false)
}

func (e Env) grokSessionFor(ctx context.Context, bot BotRow, run RunRow, site Site, grokHome string) (string, bool, error) {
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
		return derefOptional(known), known != nil, nil
	}
	pids, err := e.H.PanePIDs(ctx, run)
	if err != nil {
		return "", false, err
	}
	taken, cwd, err := e.sessionInputs(ctx, bot, run)
	if err != nil {
		return "", false, err
	}
	picked, ok := PickSession(active, pids, cwd, taken)
	if ok && (known == nil || *known != picked) {
		if err := e.bindSession(ctx, run.ID, picked); err != nil {
			return "", false, err
		}
	}
	if ok {
		return picked, true, nil
	}
	return derefOptional(known), known != nil, nil
}

func (e Env) bindSession(ctx context.Context, runID, sid string) error {
	return e.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `UPDATE runs SET native_session_id = ? WHERE id = ?`, sid, runID)
		return err
	})
}

func (e Env) bindTranscript(ctx context.Context, runID, sid, path string) error {
	return e.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `UPDATE runs SET native_session_id = ?, transcript_path = ? WHERE id = ?`, sid, path, runID)
		return err
	})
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
			if err := rows.Scan(db.StrictDests(&sid)...); err != nil {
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

func (e Env) LoadAgy(ctx context.Context, bot BotRow, run RunRow, site Site) (sid, text string, ok bool, err error) {
	home, ok, err := e.H.AgyHome(ctx, bot, run)
	if err != nil || !ok {
		return "", "", false, err
	}
	var known *string
	if run.NativeSessionID != nil && AgyValidSessionID(*run.NativeSessionID) {
		known = run.NativeSessionID
	}
	var open []string
	if run.PaneID != nil {
		if pids, err := e.H.PanePIDs(ctx, run); err == nil {
			open, _ = AgyOpenConversations(ctx, site, pids)
		}
	}
	taken, _, err := e.sessionInputs(ctx, bot, run)
	if err != nil {
		return "", "", false, err
	}
	recorded := ""
	if site.IsLocal() && run.TranscriptPath != nil && localRegularFile(ctx, site, *run.TranscriptPath) {
		recorded = *run.TranscriptPath
	}
	candidates := append([]string{}, open...)
	if known != nil {
		candidates = append(candidates, *known)
	}
	mtimes := AgyMtimes(ctx, site, home, recorded, candidates)
	mtime := func(id string) (time.Time, bool) {
		t, ok := mtimes[id]
		return t, ok
	}
	sid, ok = AgyPickConversation(open, known, taken, mtime)
	if !ok && known != nil {
		if _, seen := mtimes[*known]; seen {
			sid, ok = *known, true
		}
	}
	if !ok {
		return "", "", false, nil
	}
	path := AgyPathOf(home, recorded, sid, site.IsLocal())
	if known == nil || *known != sid || derefOptional(run.TranscriptPath) != path {
		if err := e.bindTranscript(ctx, run.ID, sid, path); err != nil {
			return "", "", false, err
		}
	}
	if text, ok = site.Tail(ctx, path, MaxReadBytes); !ok {
		return "", "", false, nil
	}
	return sid, text, true, nil
}

func (e Env) syncAgy(ctx context.Context, bot BotRow, run RunRow, site Site) (Synced, error) {
	sid, text, ok, err := e.LoadAgy(ctx, bot, run, site)
	if err != nil || !ok {
		return Synced{Unavailable: true}, err
	}
	if err := e.H.ConsumeResume(ctx, bot, run, sid); err != nil {
		return Synced{}, err
	}
	e.H.RecordStatus(ctx, bot, run, text)
	var exchanges []Exchange
	for _, t := range ParseAgyTurns(text) {
		exchanges = append(exchanges, Exchange{Prompt: t.Prompt, PromptIndex: u64ref(t.StepIndex), Reply: t.Reply, Closed: t.Closed})
	}
	return e.syncExchanges(ctx, bot, run, site.Host, sid, exchanges, false)
}

func (e Env) syncClaude(ctx context.Context, bot BotRow, run RunRow, site Site) (Synced, error) {
	sid, ok := e.H.HerdrSession(ctx, run)
	if !ok {
		if run.NativeSessionID == nil || !ValidSessionID(*run.NativeSessionID) {
			return Synced{Unavailable: true}, nil
		}
		sid = *run.NativeSessionID
	}
	roots, err := e.H.ClaudeRoots(ctx, bot, run)
	if err != nil {
		return Synced{}, err
	}
	if len(roots) == 0 {
		return Synced{Unavailable: true}, nil
	}
	recorded := ""
	if p := strings.TrimSpace(derefOptional(run.TranscriptPath)); p != "" && WithinProjects(p, roots) {
		recorded = p
	}
	path, body, found, err := ClaudeTail(ctx, site, roots, sid, recorded)
	if err != nil {
		return Synced{}, err
	}
	if !found {
		return Synced{Unavailable: true}, nil
	}
	if run.NativeSessionID == nil || *run.NativeSessionID != sid || derefOptional(run.TranscriptPath) != path {
		if err := e.bindTranscript(ctx, run.ID, sid, path); err != nil {
			return Synced{}, err
		}
	}
	e.H.RecordRuntime(ctx, bot, run, body)
	if err := e.markScheduled(ctx, bot, body); err != nil {
		return Synced{}, err
	}
	return e.syncExchanges(ctx, bot, run, site.Host, sid, ParseClaudeExchanges(body), true)
}

func (e Env) syncExchanges(ctx context.Context, bot BotRow, run RunRow, host, sid string, exchanges []Exchange, claude bool) (Synced, error) {
	var pending *string
	if n := len(exchanges); n > 0 && !exchanges[n-1].Closed {
		p := exchanges[n-1].Prompt
		pending = &p
	}
	var cutoff *string
	if claude {
		var err error
		if cutoff, err = e.baselineAt(ctx, run.ID); err != nil {
			return Synced{}, err
		}
	}
	first := claude && cutoff == nil
	done, err := e.doneTurnKeys(ctx, sid)
	if err != nil {
		return Synced{}, err
	}
	lastClosed := -1
	for i, ex := range exchanges {
		if ex.Closed && ex.ScheduledPromptID == "" {
			lastClosed = i
		}
	}
	imported := 0
	for i, ex := range exchanges {
		if !ex.Closed {
			continue
		}
		if cutoff != nil && ex.At != nil && *ex.At <= *cutoff {
			continue
		}
		key := ex.Key()
		if ex.ScheduledPromptID != "" {
			recovered, err := e.recoverScheduled(ctx, bot, sid, ex, key)
			if err != nil {
				return Synced{}, err
			}
			if recovered {
				imported++
			}
			continue
		}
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
		newest := i == lastClosed && !(first && pending != nil)
		ok, err := e.importExchange(ctx, bot, run, host, sid, ex, key, newest, first)
		if err != nil {
			return Synced{}, err
		}
		if ok {
			imported++
			done[key] = true
		}
	}
	if first {
		if err := e.takeBaseline(ctx, run.ID, exchanges); err != nil {
			return Synced{}, err
		}
	}
	return Synced{Imported: imported, Pending: pending}, nil
}

func (e Env) baselineAt(ctx context.Context, runID string) (*string, error) {
	var at *string
	err := e.Store.Read(func(q db.CoreConn) error {
		run, _, err := RunByID(ctx, q, runID)
		at = run.TranscriptBaselineAt
		return err
	})
	return at, err
}

func (e Env) takeBaseline(ctx context.Context, runID string, exchanges []Exchange) error {
	at := ""
	for _, ex := range exchanges {
		if ex.Closed && ex.At != nil && *ex.At > at {
			at = *ex.At
		}
	}
	return e.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `UPDATE runs SET transcript_baseline_at = ? WHERE id = ? AND transcript_baseline_at IS NULL`, at, runID)
		return err
	})
}

func (e Env) doneTurnKeys(ctx context.Context, sid string) (map[string]bool, error) {
	done := map[string]bool{}
	err := e.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT native_turn_id FROM turns WHERE native_session_id = ? AND native_turn_id IS NOT NULL`, sid)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(db.StrictDests(&k)...); err != nil {
				return err
			}
			done[k] = true
		}
		return rows.Err()
	})
	return done, err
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

func derefOptional(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func u64ref(v uint64) *uint64 { return &v }

func localRegularFile(ctx context.Context, site Site, path string) bool {
	if !strings.HasPrefix(path, "/") {
		return false
	}
	info, err := site.Files.Stat(ctx, path)
	return err == nil && info.Mode().IsRegular()
}
