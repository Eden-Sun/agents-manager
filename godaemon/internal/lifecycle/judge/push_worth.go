package judge

import (
	"context"
	"math"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	PushWorthVerdict     = "push_worth"
	PushWorthThreshold   = 0.35
	pushPromptChars      = 1000
	pushReplyChars       = 4000
	pushMatchedLineChars = 120
	pushQuestion         = "should_notify"
)

type PushWorthSample struct {
	BotID      string
	ProjectID  string
	Kind       string
	TurnID     string
	UserPrompt string
	Reply      string
}

func ShouldNotifyProb(p float64) bool {
	return math.IsNaN(p) || math.IsInf(p, 0) || p >= PushWorthThreshold
}

func (s *Service) EvaluatePushWorth(ctx context.Context, cfg Config, smp PushWorthSample) (*float64, error) {
	var label string
	if err := s.store.Read(func(q db.CoreConn) error {
		p, err := db.ProjectByID(ctx, q, smp.ProjectID)
		if err != nil || p == nil {
			return err
		}
		label = p.Label
		return nil
	}); err != nil {
		return nil, err
	}
	if Gate(cfg, smp.ProjectID, label, 0) != SkipNone {
		return nil, nil
	}
	seen, err := countWhere(ctx, s.store, "SELECT COUNT(*) FROM judge_shadow WHERE run_id = ? AND regex_verdict = ?", smp.TurnID, PushWorthVerdict)
	if err != nil || seen > 0 {
		return nil, err
	}
	prompt := clipEllipsis(Mask(smp.UserPrompt), pushPromptChars)
	reply := clipEllipsis(Mask(smp.Reply), pushReplyChars)
	if strings.TrimSpace(reply) == "" {
		return nil, nil
	}
	preview := previewLine(reply)
	slot, err := s.reserve(ctx, cfg, Sample{BotID: smp.BotID, RunID: smp.TurnID, ProjectID: smp.ProjectID, Kind: smp.Kind}, label, preview, false, PushWorthVerdict)
	if err != nil {
		return nil, nil
	}
	body, err := serdejson.MarshalSorted(PushWorthRequestBody(cfg.Model, prompt, reply))
	if err != nil {
		return nil, s.settleAndFail(ctx, slot, 0, err)
	}
	started := s.clock.MonoNow()
	resp, evalErr := s.llm.Evaluate(ctx, ports.JudgeRequest{Kind: smp.Kind, Body: body})
	ms := s.clock.Since(started).Milliseconds()
	var a answer
	if evalErr == nil {
		a, evalErr = parseNoul(resp.Body, pushQuestion)
	}
	if evalErr != nil {
		if err := s.settle(ctx, slot, nil, nil, nil, ms, errString(evalErr)); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if err := s.settle(ctx, slot, &a.value, a.model, a.tokens, ms, nil); err != nil {
		return nil, err
	}
	return &a.value, nil
}

func clipEllipsis(text string, max int) string {
	t := strings.TrimSpace(text)
	out := truncate(t, max)
	if len([]rune(t)) > max {
		out += "…"
	}
	return out
}

func previewLine(reply string) string {
	line := ""
	for _, l := range strings.Split(reply, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			line = t
			break
		}
	}
	var b strings.Builder
	for _, r := range line {
		if r >= 0x20 && r != 0x7f && !(r >= 0x80 && r < 0xa0) {
			b.WriteRune(r)
		}
	}
	out := truncate(b.String(), pushMatchedLineChars)
	if len([]rune(line)) > pushMatchedLineChars {
		out += "…"
	}
	return out
}

func PushWorthRequestBody(model, userPrompt, reply string) map[string]any {
	return map[string]any{
		"model": model,
		"state": map[string]any{"user_prompt": userPrompt, "reply": reply},
		"questions": map[string]any{pushQuestion: map[string]any{
			"type": "noul",
			"instructions": map[string]any{
				"question": "Should this assistant `reply` trigger a push notification to the user?",
				"focus":    "Return false for brief transitional acknowledgments or task-dispatch receipts that do not yet deliver a substantive result or ask for user action (e.g., '已分配任務', '已派給 worker 處理，完成後回報', '收到，正在跑測試稍後回報', 'Dispatched to worker, will report back'). Return true when the reply reports completed work, concrete findings, errors or blockers, or asks the user a question or decision.",
			},
			"criteria": map[string]any{
				"true":  "The reply delivers a substantive result, answer, error/blocker, or asks the user for input or a decision",
				"false": "The reply is only a brief acknowledgment, task-dispatch notice, or in-progress status update that does not need the user's attention yet",
			},
		}},
	}
}
