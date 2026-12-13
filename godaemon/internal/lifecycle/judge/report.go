package judge

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	ReportFlagThreshold = 0.8
	ReportVerdict       = "report_evidence"
	reportChars         = 12000
)

type ReportFlag struct {
	MissingVerification bool
	NeedsParent         bool
}

func (f ReportFlag) Raise() bool {
	return f.MissingVerification || f.NeedsParent
}

func (f ReportFlag) Reasons() []string {
	var out []string
	if f.MissingVerification {
		out = append(out, "missing_verification")
	}
	if f.NeedsParent {
		out = append(out, "needs_parent_action")
	}
	return out
}

func DecideReport(claimsVerified, asksParentAction float64) ReportFlag {
	return ReportFlag{
		MissingVerification: claimsVerified < ReportFlagThreshold,
		NeedsParent:         asksParentAction >= ReportFlagThreshold,
	}
}

type ReportSample struct {
	AssignmentID string
	BotID        string
	TurnID       *string
	Report       string
}

type ReportSettled struct {
	AssignmentID string
	BotID        string
	TurnID       *string
	TurnStatus   string
	Result       *string
}

type ReportDeps interface {
	Deps
	InsertSystemMessage(ctx context.Context, conversationID, note string) error
}

func (s *Service) ObserveReport(ctx context.Context, cfg Config, deps ReportDeps, smp ReportSample) (*ReportFlag, error) {
	bot, label, err := s.botRef(ctx, smp.BotID)
	if err != nil || bot == nil {
		return nil, err
	}
	if skip := Gate(cfg, bot.ProjectID, label, 0); skip == SkipDisabled || skip == SkipProjectNotListed {
		return nil, &SkipError{Skip: skip}
	}
	seen, err := countWhere(ctx, s.store, "SELECT COUNT(*) FROM judge_shadow WHERE assignment_id = ? AND regex_verdict = ?", smp.AssignmentID, ReportVerdict)
	if err != nil || seen > 0 {
		return nil, err
	}
	report := clipRunes(Mask(smp.Report), reportChars)
	digest := Fingerprint(report)
	runID, err := s.runOfTurn(ctx, smp.TurnID)
	if err != nil {
		slog.Warn("judge report run lookup failed, using assignment id", "err", err)
	}
	if runID == "" {
		runID = smp.AssignmentID
	}
	slot, err := s.reserve(ctx, cfg, Sample{BotID: smp.BotID, RunID: runID, ProjectID: bot.ProjectID, Kind: bot.Kind}, label, digest, false, ReportVerdict)
	if err != nil {
		return nil, err
	}
	if err := s.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE judge_shadow SET assignment_id = ? WHERE id = ?", smp.AssignmentID, slot)
		return err
	}); err != nil {
		return nil, err
	}
	body, err := serdejson.MarshalSorted(ReportRequestBody(cfg.Model, report))
	if err != nil {
		return nil, s.settleAndFail(ctx, slot, 0, err)
	}
	started := s.clock.MonoNow()
	resp, evalErr := s.llm.Evaluate(ctx, ports.JudgeRequest{Kind: bot.Kind, Body: body})
	ms := s.clock.Since(started).Milliseconds()
	var pair reportPair
	if evalErr == nil {
		pair, evalErr = parseReportPair(resp.Body)
	}
	if evalErr != nil {
		return nil, s.settleReport(ctx, slot, nil, nil, ms, nil, errString(evalErr))
	}
	if err := s.settleReport(ctx, slot, &pair, pair.model, ms, pair.tokens, nil); err != nil {
		return nil, err
	}
	flag := DecideReport(pair.claims, pair.asks)
	if flag.Raise() {
		if err := s.raiseReport(ctx, deps, smp, bot, flag, pair.claims, pair.asks); err != nil {
			return nil, err
		}
	}
	return &flag, nil
}

type reportPair struct {
	claims float64
	asks   float64
	model  *string
	tokens *int64
}

func parseReportPair(body []byte) (reportPair, error) {
	claims, err := parseNoul(body, "claims_verified")
	if err != nil {
		return reportPair{}, err
	}
	asks, err := parseNoul(body, "asks_parent_action")
	if err != nil {
		return reportPair{}, err
	}
	return reportPair{claims: claims.value, asks: asks.value, model: claims.model, tokens: claims.tokens}, nil
}

func (s *Service) settleReport(ctx context.Context, id string, p *reportPair, model *string, ms int64, tokens *int64, errMsg *string) error {
	var claims, asks *float64
	if p != nil {
		c, a := p.claims, p.asks
		claims, asks = &c, &a
	}
	return s.store.Write(ctx, func(q db.CoreConn) error {
		_, err := db.Patch[ShadowRow](ctx, q, id, db.Row{
			"claims_verified":    claims,
			"asks_parent_action": asks,
			"model":              model,
			"ms":                 ms,
			"input_tokens":       tokens,
			"error":              errMsg,
		})
		return err
	})
}

func (s *Service) runOfTurn(ctx context.Context, turnID *string) (string, error) {
	if turnID == nil {
		return "", nil
	}
	var run *string
	err := s.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT run_id FROM turns WHERE id = ?", *turnID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(db.StrictDests(&run)...)
		}
		return rows.Err()
	})
	if err != nil || run == nil {
		return "", err
	}
	return *run, nil
}

func (s *Service) raiseReport(ctx context.Context, deps ReportDeps, smp ReportSample, bot *db.Bot, flag ReportFlag, claims, asks float64) error {
	action := reportActionText(flag, claims, asks)
	key := "judge_report_evidence:" + smp.AssignmentID
	payload := Mark(map[string]any{
		"assignment_id":      smp.AssignmentID,
		"bot_id":             smp.BotID,
		"bot_name":           bot.Name,
		"parent_bot_id":      optionalString(derefString(bot.ParentBotID)),
		"turn_id":            optionalPtr(smp.TurnID),
		"claims_verified":    claims,
		"asks_parent_action": asks,
		"reasons":            flag.Reasons(),
		"action":             action,
	}, nil)
	botID := smp.BotID
	assignment := smp.AssignmentID
	_, inserted, err := supervisorinbox.PushInbox(ctx, s.store, key, "judge_report_evidence", &assignment, &botID, smp.TurnID, payload)
	if err != nil {
		return err
	}
	if inserted {
		deps.Emit(ctx, "supervisor_changed", map[string]any{"judge_report_evidence": key})
	}
	if parent := derefString(bot.ParentBotID); parent != "" {
		conv, err := s.conversationOf(ctx, parent)
		if err != nil {
			return err
		}
		if conv != "" {
			note := fmt.Sprintf("%s（交辦 %s，%s）", action, smp.AssignmentID, bot.Name)
			_ = deps.InsertSystemMessage(ctx, conv, note)
		}
	}
	return nil
}

func (s *Service) conversationOf(ctx context.Context, botID string) (string, error) {
	var id string
	err := s.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id FROM conversations WHERE bot_id = ?", botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(db.StrictDests(&id)...)
		}
		return rows.Err()
	})
	return id, err
}

func reportActionText(flag ReportFlag, claims, asks float64) string {
	var parts []string
	if flag.MissingVerification {
		parts = append(parts, "沒有把握說這則回報宣稱測試、建置或 CI 通過了（宣稱通過的機率 "+Pct(claims)+"）")
	}
	if flag.NeedsParent {
		parts = append(parts, "這則回報看起來要收件者動手或裁示（機率 "+Pct(asks)+"）")
	}
	return fmt.Sprintf("%s：回報證據旗標（只標記、不阻擋，門檻 %.1f）：%s。交辦狀態沒有改，也不會自動重派。",
		Badge(nil), ReportFlagThreshold, joinSemi(parts))
}

func joinSemi(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "；"
		}
		out += p
	}
	return out
}

func ReportRequestBody(model, report string) map[string]any {
	return map[string]any{
		"model": model,
		"state": map[string]any{"report": report},
		"questions": map[string]any{
			"claims_verified": map[string]any{
				"type": "noul",
				"instructions": map[string]any{
					"question": "Does `report` claim that tests, a build, a type check or CI passed?",
					"focus":    "A check that is described as still running, skipped or unconfirmed is not a claim that it passed.",
				},
				"criteria": map[string]any{
					"true":  "The report asserts at least one test run, build, lint/type check or CI run passed",
					"false": "No such claim, or the report says the check is still running, was skipped, or is unconfirmed",
				},
			},
			"asks_parent_action": map[string]any{
				"type": "noul",
				"instructions": map[string]any{
					"question": "Does `report` need its recipient — the dispatcher or the user — to do something or decide something?",
					"focus":    "Count an explicit request, an approval or deployment that is waiting on the recipient, a question left for them, or a remaining action handed to them. Do not count the reporter describing what it will do itself or what it told its own sub-agents to do. Do not count the bare line that this round did no release build and no restart.",
				},
				"criteria": map[string]any{
					"true":  "The report needs the recipient to act, approve, decide or answer",
					"false": "The report is informational; nothing is required from the recipient",
				},
			},
		},
	}
}

func clipRunes(text string, max int) string {
	return truncate(text, max)
}

func optionalPtr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}
