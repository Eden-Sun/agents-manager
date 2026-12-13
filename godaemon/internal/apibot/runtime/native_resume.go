package runtime

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type ResumeProofKind int

const (
	ResumeUnconfirmed ResumeProofKind = iota
	ResumeModelChanged
	ResumeContextUnsettled
	ResumeSessionExpired
	ResumeCheckpointTooLarge
	ResumeReceiptUnsettled
)

type ResumeProofError struct {
	Kind     ResumeProofKind
	From, To string
}

func (e ResumeProofError) Error() string {
	if reason, ok := e.StableReason(); ok {
		return reason
	}
	return "unconfirmed"
}

func (e ResumeProofError) StableReason() (string, bool) {
	switch e.Kind {
	case ResumeModelChanged:
		return "api_model_changed", true
	case ResumeContextUnsettled:
		return "api_context_unsettled", true
	case ResumeSessionExpired:
		return "api_session_expired", true
	case ResumeCheckpointTooLarge:
		return "api_checkpoint_too_large", true
	case ResumeReceiptUnsettled:
		return "api_receipt_unsettled", true
	case ResumeUnconfirmed:
	}
	return "", false
}

var resumeUnconfirmed = ResumeProofError{Kind: ResumeUnconfirmed}

func ProveNativeResume(ctx context.Context, store *db.CoreStore, bot, newRun, oldRun string) (SessionCursor, error) {
	var proof SessionCursor
	err := store.Write(ctx, func(q db.CoreConn) error {
		var err error
		proof, err = ProveResumeOn(ctx, q, bot, oldRun, &newRun)
		return err
	})
	if err != nil {
		slog.Debug("API resume proof refused", "bot", bot, "reason", err.Error())
		return SessionCursor{}, stop.APIUnconfirmed
	}
	return proof, nil
}

func resumeRow(ctx context.Context, q db.CoreConn, query string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	return true, rows.Scan(db.StrictDests(dest...)...)
}

const resumeProofSQL = "SELECT s.id,s.owner_turn_id,s.generation,s.revision,s.format_version, CASE WHEN length(CAST(s.checkpoint_json AS BLOB))<=? THEN s.checkpoint_json END, t.status, (j.session_id IS NULL) FROM api_bot_sessions s JOIN bots b ON b.id=s.bot_id JOIN projects p ON p.id=b.project_id JOIN runs old ON old.id=s.owner_run_id AND old.bot_id=b.id JOIN turns t ON t.id=s.owner_turn_id AND t.run_id=old.id JOIN conversations c ON c.id=t.conversation_id AND c.bot_id=b.id LEFT JOIN api_bot_join_receipts j ON j.session_id=s.id AND j.bot_id=b.id AND j.run_id=old.id AND j.turn_id=t.id AND j.generation=s.generation AND j.revision=s.revision WHERE b.id=? AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND s.retired_at IS NULL AND " + expiresAtSQL + ">? AND old.id=? AND old.state IN ('stopped','exited') AND t.delivery='ok' AND ((j.session_id IS NULL AND t.status IN ('completed','completed_fallback','failed') AND (SELECT count(*) FROM messages m WHERE m.turn_id=t.id AND m.role='assistant')=0 AND NOT EXISTS(SELECT 1 FROM api_bot_join_receipts y WHERE y.session_id=s.id AND y.turn_id=t.id)) OR (j.state='applied' AND ((t.status='completed' AND j.outcome='completed' AND j.final_text IS NOT NULL AND (SELECT count(*) FROM messages m WHERE m.turn_id=t.id AND m.role='assistant')=1 AND EXISTS(SELECT 1 FROM messages m WHERE m.turn_id=t.id AND m.conversation_id=c.id AND m.role='assistant' AND m.source='transcript' AND m.incomplete=0 AND m.rewound_at IS NULL AND m.content=j.final_text)) OR (t.status='failed' AND j.outcome='failed' AND j.final_text IS NULL AND (SELECT count(*) FROM messages m WHERE m.turn_id=t.id AND m.role='assistant')=0)))) AND NOT EXISTS(SELECT 1 FROM api_bot_join_receipts x WHERE x.session_id=s.id AND (x.state!='applied' OR (x.turn_id!=t.id AND x.revision>=s.revision))) AND ((? IS NULL AND NOT EXISTS(SELECT 1 FROM runs n WHERE n.bot_id=b.id AND n.state IN ('starting','running','stopping'))) OR (? IS NOT NULL AND EXISTS(SELECT 1 FROM runs n WHERE n.id=? AND n.bot_id=b.id AND n.state='running') AND NOT EXISTS(SELECT 1 FROM runs n WHERE n.bot_id=b.id AND n.id!=? AND n.state IN ('starting','running','stopping'))))"

const expiresAtSQL = "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', s.expires_at), s.expires_at)"

func ProveResumeOn(ctx context.Context, q db.CoreConn, bot, oldRun string, newRun *string) (SessionCursor, error) {
	var session, turn, status string
	var generation, revision, format int64
	var raw *string
	var unreceipted bool
	found, err := resumeRow(ctx, q, resumeProofSQL,
		[]any{db.MaxCheckpointBytes, bot, db.Now(), oldRun, newRun, newRun, newRun, newRun},
		&session, &turn, &generation, &revision, &format, &raw, &status, &unreceipted)
	if err != nil {
		return SessionCursor{}, resumeUnconfirmed
	}
	if !found || format != 1 || raw == nil {
		var expired, tooLarge bool
		diag, err := resumeRow(ctx, q, "SELECT ("+expiresAtSQL+" <= ?), (length(CAST(s.checkpoint_json AS BLOB)) > ?) FROM api_bot_sessions s WHERE s.bot_id = ? AND s.owner_run_id = ? AND s.retired_at IS NULL",
			[]any{db.Now(), db.MaxCheckpointBytes, bot, oldRun}, &expired, &tooLarge)
		switch {
		case err != nil || !diag:
			return SessionCursor{}, resumeUnconfirmed
		case expired:
			return SessionCursor{}, ResumeProofError{Kind: ResumeSessionExpired}
		case tooLarge:
			return SessionCursor{}, ResumeProofError{Kind: ResumeCheckpointTooLarge}
		}
		return SessionCursor{}, ResumeProofError{Kind: ResumeReceiptUnsettled}
	}
	value, err := serdejson.DecodeAny(*raw)
	if err != nil {
		return SessionCursor{}, resumeUnconfirmed
	}
	cp, err := db.NewCheckpoint(value)
	if err != nil {
		return SessionCursor{}, resumeUnconfirmed
	}
	state, err := runner.DecodeState(cp.Value())
	if err != nil || !runner.IsKnown(state.ProviderID()) {
		return SessionCursor{}, resumeUnconfirmed
	}
	var kind string
	var model *string
	found, err = resumeRow(ctx, q, "SELECT kind, model FROM bots WHERE id=?", []any{bot}, &kind, &model)
	if err != nil || !found {
		return SessionCursor{}, resumeUnconfirmed
	}
	target, ok := resumeTarget(kind, model, state.ProviderID())
	if !ok {
		return SessionCursor{}, resumeUnconfirmed
	}
	if !resumeModelMatches(&state, target) {
		from := ""
		if n := len(state.Responses); n > 0 {
			from = state.Responses[n-1].Model
		}
		return SessionCursor{}, ResumeProofError{Kind: ResumeModelChanged, From: from, To: target}
	}
	if !StartupContextSettled(&state, status == "failed" || unreceipted) {
		return SessionCursor{}, ResumeProofError{Kind: ResumeContextUnsettled}
	}
	return SessionCursor{Identity: core.AdapterIdentity{SessionID: session, BotID: bot, RunID: oldRun, TurnID: turn, Generation: generation}, Revision: revision}, nil
}

func resumeTarget(kind string, model *string, provider string) (string, bool) {
	var want, fallback string
	switch kind {
	case kinds.ClaudeAPI:
		want, fallback = anthropic.ID, config.APIBotModel
	case kinds.OpenAIAPI:
		want, fallback = openai.ID, "gpt-6.2-astra"
	default:
		return "", false
	}
	if model != nil {
		fallback = *model
	}
	return fallback, provider == want
}

func resumeModelMatches(state *core.State, target string) bool {
	if state.ProviderID() != openai.ID {
		return anthropic.CheckpointMatchesModel(state, target)
	}
	approved := func(model string) bool {
		_, ok := config.OpenAIAPIEffortsForModel(model)
		return ok && model == strings.TrimSpace(model)
	}
	return approved(target) && !slices.ContainsFunc(state.Responses, func(r core.Response) bool { return !approved(r.Model) })
}
