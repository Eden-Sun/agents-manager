package judge

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	MaxStuckCandidates = 200
	StuckAfterSecs     = 180
	AlertThreshold     = 0.7
	stuckKind          = "judge_stuck_screen"
	stuckQuestion      = "blocked_by_dialog"
)

type Stuck struct {
	BotID      string
	RunID      string
	PaneID     string
	TurnID     string
	WaitedSecs int64
}

type Deps interface {
	Emit(ctx context.Context, event string, payload map[string]any)
}

type StuckDeps interface {
	Deps
	ReadPane(ctx context.Context, run db.Run, paneID, kind string) (text string, ok bool, err error)
}

func StuckCandidates(ctx context.Context, store *db.CoreStore, now time.Time, afterSecs int64) ([]Stuck, error) {
	cutoff := isoAt(now.Add(-time.Duration(afterSecs) * time.Second))
	var out []Stuck
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT b.id, r.id, r.pane_id, t.id,
                CAST((julianday('now') - julianday(t.created_at)) * 86400 AS INTEGER)
           FROM turns t JOIN conversations c ON c.id = t.conversation_id
           JOIN bots b ON b.id = c.bot_id AND b.deleted_at IS NULL
           JOIN runs r ON r.bot_id = b.id AND r.state = 'running' AND r.agent_status = 'idle' AND r.pane_id IS NOT NULL
          WHERE t.status = 'queued' AND t.created_at <= ?
          ORDER BY t.created_at ASC, t.rowid ASC
          LIMIT ?`, cutoff, MaxStuckCandidates)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c Stuck
			if err := rows.Scan(db.StrictDests(&c.BotID, &c.RunID, &c.PaneID, &c.TurnID, &c.WaitedSecs)...); err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) botRef(ctx context.Context, botID string) (*db.Bot, string, error) {
	var bot *db.Bot
	label := ""
	err := s.store.Read(func(q db.CoreConn) error {
		b, err := db.Fetch[db.Bot](ctx, q, botID)
		if err != nil || b == nil {
			return err
		}
		bot = b
		p, err := db.ProjectByID(ctx, q, b.ProjectID)
		if err != nil {
			return err
		}
		if p != nil {
			label = p.Label
		}
		return nil
	})
	return bot, label, err
}

func (s *Service) InspectStuck(ctx context.Context, cfg Config, deps StuckDeps, c Stuck) (*float64, error) {
	bot, label, err := s.botRef(ctx, c.BotID)
	if err != nil || bot == nil {
		return nil, err
	}
	if skip := Gate(cfg, bot.ProjectID, label, 0); skip == SkipDisabled || skip == SkipProjectNotListed {
		return nil, &SkipError{Skip: skip}
	}
	var run *db.Run
	if err := s.store.Read(func(q db.CoreConn) error {
		r, err := db.ActiveRun(ctx, q, c.BotID)
		run = r
		return err
	}); err != nil || run == nil || run.ID != c.RunID {
		return nil, err
	}
	text, ok, err := deps.ReadPane(ctx, *run, c.PaneID, bot.Kind)
	if err != nil || !ok {
		return nil, err
	}
	if screen.ComposerIsIdle(lines(text)) {
		return nil, nil
	}
	tail := Tail(text)
	digest := Fingerprint(tail)
	seen, err := s.stuckSeen(ctx, c.RunID, digest)
	if err != nil || seen {
		return nil, err
	}
	id, err := s.reserve(ctx, cfg, Sample{BotID: c.BotID, RunID: c.RunID, ProjectID: bot.ProjectID, Kind: bot.Kind}, label, digest, false, "stuck_queued")
	if err != nil {
		return nil, err
	}
	body, err := serdejson.MarshalSorted(StuckRequestBody(cfg.Model, bot.Kind, c.WaitedSecs, tail))
	if err != nil {
		return nil, s.settleAndFail(ctx, id, 0, err)
	}
	started := s.clock.MonoNow()
	resp, err := s.llm.Evaluate(ctx, ports.JudgeRequest{Kind: bot.Kind, Body: body})
	ms := s.clock.Since(started).Milliseconds()
	if err != nil {
		return nil, s.settleAndFail(ctx, id, ms, err)
	}
	a, err := parseNoul(resp.Body, stuckQuestion)
	if err != nil {
		return nil, s.settleAndFail(ctx, id, ms, err)
	}
	if err := s.settle(ctx, id, &a.value, a.model, a.tokens, ms, nil); err != nil {
		return nil, err
	}
	p := a.value
	if p >= AlertThreshold {
		key := fmt.Sprintf("%s:%s:%s", stuckKind, c.RunID, digest)
		payload := Mark(map[string]any{
			"bot_id":      c.BotID,
			"bot_name":    bot.Name,
			"kind":        bot.Kind,
			"run_id":      c.RunID,
			"turn_id":     c.TurnID,
			"waited_secs": c.WaitedSecs,
			"probability": p,
			"screen_tail": tail,
			"action":      Badge(&p) + "：這顆 bot 有 prompt 排著送不出去，畫面底部看起來有一個 daemon 不認得的選單／確認框在等人選。到「終端」分頁看一眼、替它選完；認得的框請開票讓 daemon 學會。daemon 沒有按任何鍵。",
		}, &p)
		_, inserted, err := supervisorinbox.PushInbox(ctx, s.store, key, stuckKind, nil, &c.BotID, &c.TurnID, payload)
		if err != nil {
			return nil, err
		}
		if inserted {
			deps.Emit(ctx, "supervisor_changed", map[string]any{stuckKind: key})
		}
	}
	return &p, nil
}

func (s *Service) stuckSeen(ctx context.Context, runID, digest string) (bool, error) {
	n, err := countWhere(ctx, s.store, "SELECT COUNT(*) FROM judge_shadow WHERE run_id = ? AND regex_verdict = 'stuck_queued' AND matched_line = ?", runID, digest)
	return n > 0, err
}

func (s *Service) settleAndFail(ctx context.Context, id string, ms int64, cause error) error {
	if err := s.settle(ctx, id, nil, nil, nil, ms, errString(cause)); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

func Fingerprint(tail string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(tail))
	return fmt.Sprintf("%016x", h.Sum64())
}

func StuckRequestBody(model, kind string, waitedSecs int64, tail string) map[string]any {
	return map[string]any{
		"model": model,
		"state": map[string]any{"agent": kind, "queued_prompt_waiting_secs": waitedSecs, "screen": tail},
		"questions": map[string]any{stuckQuestion: map[string]any{
			"type": "noul",
			"instructions": map[string]any{
				"question": "At the bottom of `screen`, is the agent program's own interface currently showing a menu, selection list, or confirmation dialog that is waiting for the user to choose or confirm something?",
				"focus":    "Only the live state at the bottom of the screen counts. Options drawn by the interface look like numbered or bulleted choices with a cursor marker, Yes/No or Enter/Esc hints. Ignore menus or dialogs that are merely quoted inside the agent's prose, code, diffs or logs above. A plain empty input box with a prompt cursor, or a spinner showing the agent is working, is not a dialog.",
			},
			"criteria": map[string]any{
				"true":  "A live menu or confirmation dialog drawn by the interface is waiting for input right now",
				"false": "No dialog: the interface shows an input box, streaming output, a spinner, or only quoted text",
			},
		}},
	}
}
