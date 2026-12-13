package judge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type askFresh struct {
	known bool
	seen  bool
}

func (f *askFresh) pending(ctx context.Context, deps AskDeps, bot db.Bot, run db.Run, tool string) bool {
	if f.known {
		return f.seen
	}
	f.seen = deps.QuestionPending(ctx, bot, run, tool)
	f.known = true
	return f.seen
}

type askContext struct {
	turnID string
	prompt string
}

func (s *Service) silentAskGate(ctx context.Context, cfg Config, bot db.Bot) bool {
	handed, label, err := s.handedOffAndLabel(ctx, bot.ProjectID)
	if err != nil {
		return true
	}
	if skip := Gate(cfg, bot.ProjectID, label, 0); skip == SkipDisabled || skip == SkipProjectNotListed {
		return true
	}
	return handed
}

func (s *Service) currentPrompt(ctx context.Context, botID, runID string) (*askContext, error) {
	var out *askContext
	err := s.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT t.id, COALESCE(NULLIF(TRIM(t.prompt_text), ''),
                         (SELECT m.content FROM messages m WHERE m.turn_id = t.id AND m.role = 'user' ORDER BY m.created_at ASC, m.id ASC LIMIT 1))
           FROM turns t JOIN conversations c ON c.id = t.conversation_id
          WHERE c.bot_id = ? AND t.run_id = ? AND t.status <> 'queued'
          ORDER BY (t.status = 'in_flight') DESC, t.created_at DESC, t.rowid DESC
          LIMIT 1`, botID, runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		var id string
		var text *string
		if err := rows.Scan(db.StrictDests(&id, &text)...); err != nil {
			return err
		}
		if text != nil && strings.TrimSpace(*text) != "" {
			out = &askContext{turnID: id, prompt: *text}
		}
		return nil
	})
	return out, err
}

func (s *Service) stillCurrent(ctx context.Context, cfg Config, deps AskDeps, botID, runID, tool, turnID string, fresh *askFresh) (bool, error) {
	bot, err := botByID(ctx, s.store, botID)
	if err != nil || bot == nil {
		return false, err
	}
	run, err := s.activeRun(ctx, botID)
	if err != nil || run == nil {
		return false, err
	}
	if bot.DeletedAt != nil || run.ID != runID {
		return false, nil
	}
	if s.silentAskGate(ctx, cfg, *bot) {
		return false, nil
	}
	cur, err := s.currentPrompt(ctx, botID, runID)
	if err != nil || cur == nil || cur.turnID != turnID {
		return false, err
	}
	if !fresh.pending(ctx, deps, *bot, *run, tool) {
		return false, nil
	}
	bot, err = botByID(ctx, s.store, botID)
	if err != nil || bot == nil || bot.DeletedAt != nil {
		return false, err
	}
	active, err := s.activeRun(ctx, botID)
	if err != nil || active == nil || active.ID != runID {
		return false, err
	}
	if s.silentAskGate(ctx, cfg, *bot) {
		return false, nil
	}
	cur, err = s.currentPrompt(ctx, botID, runID)
	return err == nil && cur != nil && cur.turnID == turnID, err
}

func hintWarn(err error) {
	if err != nil {
		slog.Warn("judge ask_option hint skipped", "err", err)
	}
}

func (s *Service) HintFor(ctx context.Context, cfg Config, deps AskDeps, spawn Spawner, bot db.Bot, runID, toolUseID string, input map[string]any, freshPending bool) map[string]any {
	if !cfg.Enabled || len(Askable(input)) == 0 || toolUseID == "" || s.silentAskGate(ctx, cfg, bot) {
		return nil
	}
	cur, err := s.currentPrompt(ctx, bot.ID, runID)
	if err != nil || cur == nil {
		hintWarn(err)
		return nil
	}
	fresh := askFresh{known: freshPending, seen: freshPending}
	ok, err := s.stillCurrent(ctx, cfg, deps, bot.ID, runID, toolUseID, cur.turnID, &fresh)
	if err != nil || !ok {
		hintWarn(err)
		return nil
	}
	pending, err := s.LookupAsk(ctx, runID, toolUseID)
	if err != nil {
		hintWarn(err)
		return nil
	}
	switch pending.Kind {
	case AskHint:
		hint, err := s.storedHint(ctx, pending.Hint, cur.turnID)
		hintWarn(err)
		return hint
	case AskNoHint:
		return nil
	case AskNever:
	}
	flight := fmt.Sprintf("%s:%s", runID, toolUseID)
	if !takeFlight(flight) {
		return nil
	}
	spawn.Go(context.WithoutCancel(ctx), "judge ask_option", func(bg context.Context) {
		defer releaseFlight(flight)
		if _, err := s.AskContext(bg, cfg, deps, bot.ID, runID, toolUseID, input, cur); err != nil {
			slog.Debug("judge ask_option skipped", "err", err)
		}
	})
	return nil
}

func (s *Service) storedHint(ctx context.Context, hint map[string]any, turnID string) (map[string]any, error) {
	ledgerID, _ := hint["ledger_id"].(string)
	var matched *string
	if err := s.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT matched_line FROM judge_shadow WHERE id = ?", ledgerID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(db.StrictDests(&matched)...)
		}
		return rows.Err()
	}); err != nil || matched == nil {
		return nil, err
	}
	var stored map[string]any
	if err := json.Unmarshal([]byte(*matched), &stored); err != nil {
		return nil, err
	}
	if t, _ := stored["turn_id"].(string); t != turnID {
		return nil, nil
	}
	return hint, nil
}

func (s *Service) Ask(ctx context.Context, cfg Config, deps AskDeps, botID, runID, toolUseID string, input map[string]any) (bool, error) {
	cur, err := s.currentPrompt(ctx, botID, runID)
	if err != nil {
		return false, err
	}
	return s.AskContext(ctx, cfg, deps, botID, runID, toolUseID, input, cur)
}

func (s *Service) AskContext(ctx context.Context, cfg Config, deps AskDeps, botID, runID, toolUseID string, input map[string]any, cur *askContext) (bool, error) {
	if !cfg.Enabled {
		return false, nil
	}
	bot, err := botByID(ctx, s.store, botID)
	if err != nil || bot == nil || bot.DeletedAt != nil {
		return false, err
	}
	if s.silentAskGate(ctx, cfg, *bot) {
		return false, nil
	}
	questions := Askable(input)
	if len(questions) == 0 {
		return false, nil
	}
	if pending, err := s.LookupAsk(ctx, runID, toolUseID); err != nil || pending.Kind != AskNever {
		return false, err
	}
	if !deps.KeyReady(ctx) || cur == nil {
		return false, nil
	}
	fresh := askFresh{}
	if ok, err := s.stillCurrent(ctx, cfg, deps, botID, runID, toolUseID, cur.turnID, &fresh); err != nil || !ok {
		return false, err
	}
	prompt := promptTail(cur.prompt)
	if prompt == "" {
		return false, nil
	}
	label, err := s.projectLabelOf(ctx, bot.ProjectID)
	if err != nil {
		return false, err
	}
	matched, err := json.Marshal(map[string]any{"tool_use_id": toolUseID, "turn_id": cur.turnID})
	if err != nil {
		return false, err
	}
	slot, err := s.reserve(ctx, cfg, Sample{BotID: botID, RunID: runID, ProjectID: bot.ProjectID, Kind: bot.Kind}, label, string(matched), false, AskVerdict)
	if err != nil {
		var skip *SkipError
		if errors.As(err, &skip) {
			return false, nil
		}
		return false, err
	}
	if ok, err := s.stillCurrent(ctx, cfg, deps, botID, runID, toolUseID, cur.turnID, &fresh); err != nil {
		return false, err
	} else if !ok {
		return false, s.markAsk(ctx, slot, "stale", nil)
	}
	body, err := serdejson.MarshalSorted(AskRequestBody(cfg.Model, prompt, questions))
	if err != nil {
		return false, s.markAsk(ctx, slot, "stale", nil)
	}
	started := s.clock.MonoNow()
	resp, evalErr := s.llm.Evaluate(ctx, ports.JudgeRequest{Kind: bot.Kind, Body: body})
	ms := s.clock.Since(started).Milliseconds()
	var answer askAnswer
	if evalErr == nil {
		answer, evalErr = parseAskAnswer(resp.Body, questions)
	}
	fresh = askFresh{}
	if ok, err := s.stillCurrent(ctx, cfg, deps, botID, runID, toolUseID, cur.turnID, &fresh); err != nil {
		return false, err
	} else if !ok {
		return false, s.markAsk(ctx, slot, "stale", &ms)
	}
	if evalErr != nil {
		tool, err := toolUseMatched(toolUseID)
		if err != nil {
			return false, err
		}
		if err := s.writeAskRow(ctx, slot, tool, nil, nil, &ms, errString(evalErr)); err != nil {
			return false, err
		}
		return false, nil
	}
	outcome := askOutcome(toolUseID, questions, answer.scores)
	outcome["turn_id"] = cur.turnID
	outcomeJSON, err := json.Marshal(outcome)
	if err != nil {
		return false, err
	}
	if err := s.writeAskRow(ctx, slot, outcomeJSON, answer.model, answer.tokens, &ms, nil); err != nil {
		return false, err
	}
	if ok, err := s.stillCurrent(ctx, cfg, deps, botID, runID, toolUseID, cur.turnID, &fresh); err != nil {
		return false, err
	} else if !ok {
		return false, s.markAskStale(ctx, slot, toolUseID)
	}
	deps.Emit(ctx, AskEvent, map[string]any{"bot_id": botID, "run_id": runID, "tool_use_id": toolUseID})
	return true, nil
}

func toolUseMatched(toolUseID string) (json.RawMessage, error) {
	return json.Marshal(map[string]string{"tool_use_id": toolUseID})
}

func (s *Service) projectLabelOf(ctx context.Context, projectID string) (string, error) {
	_, label, err := s.handedOffAndLabel(ctx, projectID)
	return label, err
}

func (s *Service) writeAskRow(ctx context.Context, slot string, matched json.RawMessage, model *string, tokens *int64, ms *int64, errMsg *string) error {
	return s.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE judge_shadow SET matched_line = ?, model = ?, ms = ?, input_tokens = ?, error = ? WHERE id = ?",
			string(matched), model, ms, tokens, errMsg, slot)
		return err
	})
}

func (s *Service) markAskStale(ctx context.Context, slot, toolUseID string) error {
	matched, err := toolUseMatched(toolUseID)
	if err != nil {
		return err
	}
	return s.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE judge_shadow SET matched_line = ?, error = 'stale' WHERE id = ?", string(matched), slot)
		return err
	})
}

func (s *Service) markAsk(ctx context.Context, slot, reason string, ms *int64) error {
	return s.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE judge_shadow SET error = ?, ms = COALESCE(?, ms) WHERE id = ?", reason, ms, slot)
		return err
	})
}
