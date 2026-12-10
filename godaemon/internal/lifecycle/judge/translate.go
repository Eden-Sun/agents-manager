package judge

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	TranslateFidelityVerdict = "translate_fidelity"
	translateChars           = 6000
	translateMatchedChars    = 500
	translateQuestion        = "is_faithful"
	translatePrompt          = "Does the TRANSLATION convey the same meaning as the SOURCE, written in Traditional Chinese (Taiwan)? Minor wording choices, translated or kept proper nouns, and omitted English glosses are acceptable; missing or added content is not."
	translateMessageSQL      = "SELECT b.id, b.project_id, p.label, b.kind FROM messages m " +
		"JOIN conversations c ON c.id = m.conversation_id " +
		"JOIN bots b ON b.id = c.bot_id " +
		"LEFT JOIN projects p ON p.id = b.project_id " +
		"WHERE m.id = ?"
)

func TranslateRequestBody(model, source, translation string) map[string]any {
	return map[string]any{
		"model": model,
		"state": map[string]any{"source": source, "translation": translation},
		"questions": map[string]any{translateQuestion: map[string]any{
			"type":         "noul",
			"instructions": map[string]any{"question": translatePrompt},
		}},
	}
}

func (s *Service) EvaluateTranslateFidelity(ctx context.Context, cfg Config, messageID, source, translation string) *float64 {
	if !cfg.Enabled {
		return nil
	}
	botID, projectID, label, kind := "", "*", "", "claude"
	_ = s.store.Read(func(q db.CoreConn) error {
		var b, p, k string
		var l sql.NullString
		rows, err := q.QueryContext(ctx, translateMessageSQL, messageID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() && rows.Scan(&b, &p, &l, &k) == nil {
			botID, projectID, label, kind = b, p, l.String, k
		}
		return rows.Err()
	})
	if Gate(cfg, projectID, label, 0) != SkipNone {
		return nil
	}
	maskedSource := truncate(Mask(source), translateChars)
	maskedTranslation := truncate(Mask(translation), translateChars)
	slot, err := s.reserve(ctx, cfg, Sample{BotID: botID, RunID: messageID, ProjectID: projectID, Kind: kind}, label, truncate(maskedTranslation, translateMatchedChars), false, TranslateFidelityVerdict)
	if err != nil {
		slog.Debug("translate fidelity reserve skipped or failed", "error", err)
		return nil
	}
	started := s.clock.MonoNow()
	var a answer
	body, evalErr := serdejson.MarshalSorted(TranslateRequestBody(cfg.Model, maskedSource, maskedTranslation))
	if evalErr == nil {
		var resp ports.JudgeResponse
		if resp, evalErr = s.llm.Evaluate(ctx, ports.JudgeRequest{Kind: kind, Body: body}); evalErr == nil {
			a, evalErr = parseNoul(resp.Body, translateQuestion)
		}
	}
	ms := s.clock.Since(started).Milliseconds()
	if evalErr != nil {
		if err := s.settle(ctx, slot, nil, nil, nil, ms, errString(evalErr)); err != nil && !errors.Is(err, context.Canceled) {
			slog.Debug("translate fidelity settle failed", "error", err)
		}
		slog.Debug("translate fidelity ask failed, fail open", "error", evalErr)
		return nil
	}
	if err := s.settle(ctx, slot, &a.value, a.model, a.tokens, ms, nil); err != nil {
		slog.Debug("translate fidelity settle failed", "error", err)
	}
	return &a.value
}
