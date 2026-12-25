package prompt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	draftTurnSQL = "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, created_at, prompt_text, auto_resend, composer_draft_proof)\n         VALUES (?,?,?,'web','in_flight','pending',?,?,?,0,?)"
	draftMsgSQL  = "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES (?,?,?,'user',?,'web',?)"
	unknownSQL   = "SELECT id FROM turns WHERE conversation_id=? AND delivery='unknown' AND status='in_flight' LIMIT 1"
	unsentDraft  = "the draft was not submitted and its turn could not be withdrawn"
)

type DraftPanes interface {
	DraftPane(c Client) composerdraft.Pane
}

type DraftSubmitDeps struct {
	Draft composerdraft.Service
	Panes DraftPanes
	Memo  PaneTypedMemo
}

type DraftSubmitter struct {
	o *Orchestrator
	d DraftSubmitDeps
}

func NewDraftSubmitter(o *Orchestrator, d DraftSubmitDeps) (*DraftSubmitter, error) {
	if o == nil || d.Draft.Store == nil || d.Draft.Files == nil || d.Draft.Clock == nil || d.Draft.Host == nil || d.Panes == nil || d.Memo == nil {
		return nil, ErrMissingDeps
	}
	return &DraftSubmitter{o: o, d: d}, nil
}

type SubmitDraftError struct {
	Err                  *ports.LcError
	EnterMayHaveBeenSent bool
}

func (e *SubmitDraftError) Error() string { return e.Err.Error() }
func (e *SubmitDraftError) Unwrap() error { return e.Err }

func noKey(err error) *SubmitDraftError {
	return &SubmitDraftError{Err: asLc(err)}
}

func mayHaveSent(err error) *SubmitDraftError {
	return &SubmitDraftError{Err: asLc(err), EnterMayHaveBeenSent: true}
}

func asLc(err error) *ports.LcError {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		return lc
	}
	return lcUp(err)
}

func (o *Orchestrator) SubmitGates(ctx context.Context, botID string, bot db.Bot, conv string) (db.Run, error) {
	if r := o.metaStopRefusal(ctx, bot); r != nil {
		return db.Run{}, r
	}
	if r := MaintenanceRefusal(ctx, o.d.Maintenance, AdmissionGated); r != nil {
		return db.Run{}, r
	}
	if o.onPhone(botID) {
		return db.Run{}, phoneRefusal()
	}
	run, err := readActiveRun(ctx, o.d.Store, botID)
	if err != nil {
		return db.Run{}, lcUp(err)
	}
	if run == nil {
		return db.Run{}, lcConflict("bot has no active run", map[string]any{})
	}
	if run.State != "running" {
		return db.Run{}, lcConflict("run is not running", map[string]any{"run_id": run.ID, "state": run.State})
	}
	if r := metaSwitchRefusal(bot, *run); r != nil {
		return db.Run{}, r
	}
	if r := o.metaLaunchedRefusal(ctx, bot, *run); r != nil {
		return db.Run{}, r
	}
	if run.AgentStatus == "blocked" {
		return db.Run{}, lcConflict("agent is blocked; answer the prompt first", map[string]any{"run_id": run.ID})
	}
	inFlight, err := readInFlight(ctx, o.d.Store, run.ID)
	if err != nil {
		return db.Run{}, lcUp(err)
	}
	if inFlight != nil {
		return db.Run{}, lcConflict("a turn is already in flight", map[string]any{"turn_id": inFlight.ID})
	}
	if expected, left, waiting := o.d.ResumeGate.Check(ctx, bot, *run, conv); waiting {
		return db.Run{}, lcConflict("resume_unverified", map[string]any{"run_id": run.ID, "session_id": expected, "retry_after_s": max(int64(left/time.Second), 1)})
	}
	if err := o.d.Guards.PaneReadyForPrompt(ctx, bot, *run, conv); err != nil {
		return db.Run{}, err
	}
	var unknown []string
	if err := o.d.Store.Read(func(q db.CoreConn) error {
		var err error
		unknown, err = messageIDs(ctx, q, unknownSQL, conv)
		return err
	}); err != nil {
		return db.Run{}, lcUp(err)
	}
	if len(unknown) > 0 {
		return db.Run{}, lcConflict("a previous turn has unknown delivery; abandon it first", map[string]any{"turn_id": unknown[0]})
	}
	return *run, nil
}

func (s *DraftSubmitter) race(point, botID string) {
	if s.d.Draft.OnRace != nil {
		s.d.Draft.OnRace(point, botID)
	}
}

func (s *DraftSubmitter) Submit(ctx context.Context, botID, expectToken, clientRequestID string) (ports.PromptOut, error) {
	guard, err := s.o.d.Locks.LockBot(ctx, ports.BotID(botID))
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	defer guard.Unlock()
	detached, cancel, derr := detachAfterLock(ctx)
	if derr != nil {
		return ports.PromptOut{}, lcUp(derr)
	}
	defer cancel()
	out, serr := s.SubmitLocked(detached, botID, expectToken, clientRequestID)
	if serr != nil {
		return ports.PromptOut{}, serr.Err
	}
	return out, nil
}

func (s *DraftSubmitter) withdrawUnsubmitted(ctx context.Context, botID string, run db.Run, turnID, msgID string, rejection *ports.LcError) (ports.PromptOut, *SubmitDraftError) {
	out, un := s.o.d.Prompts.RetractUnsentTurn(ctx, botID, turnID, msgID)
	switch {
	case un != nil:
		return ports.PromptOut{}, mayHaveSent(s.o.d.Prompts.Answer(un, run.ID, turnID, msgID, unsentDraft))
	case out == AlreadySettled:
		answer, err := s.o.d.Prompts.AnswerForTurnID(ctx, turnID)
		if err != nil {
			return ports.PromptOut{}, mayHaveSent(err)
		}
		return answer, nil
	}
	return ports.PromptOut{}, noKey(rejection)
}

func (s *DraftSubmitter) markPaneTyped(ctx context.Context, runID string) error {
	s.d.Memo.RememberPaneTyped(ports.RunID(runID))
	return s.o.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, setPaneTypedSQL, runID)
		return err
	})
}

func (s *DraftSubmitter) SubmitLocked(ctx context.Context, botID, expectToken, clientRequestID string) (ports.PromptOut, *SubmitDraftError) {
	o := s.o
	if err := o.d.ResumeGate.Wired(); err != nil {
		return ports.PromptOut{}, noKey(err)
	}
	if err := o.d.Interrupt.SettleLocked(ctx, ports.BotID(botID), stop.EvidenceNothing); err != nil {
		slog.Warn("上一次打斷欠著的收尾還是寫不進去", "bot", botID, "error", err)
	}
	if err := o.d.Owed.SettleLocked(ctx, ports.BotID(botID)); err != nil {
		slog.Warn("欠著的送達結果還是寫不進去", "bot", botID, "error", err)
	}
	if strings.TrimSpace(clientRequestID) == "" {
		return ports.PromptOut{}, noKey(lcBad("client_request_id must not be empty"))
	}
	if strings.TrimSpace(expectToken) == "" {
		return ports.PromptOut{}, noKey(lcBad("submit_draft needs the expect_draft_token the 409 showed"))
	}
	bot, err := readBot(ctx, o.d.Store, botID)
	if err != nil {
		return ports.PromptOut{}, noKey(err)
	}
	if bot == nil || bot.DeletedAt != nil {
		return ports.PromptOut{}, noKey(lcNotFound("bot"))
	}
	conv, err := db.EnsureConversationID(ctx, o.d.Store, botID)
	if err != nil {
		return ports.PromptOut{}, noKey(err)
	}
	var existing *db.Turn
	if err := o.d.Store.Read(func(q db.CoreConn) error {
		var err error
		existing, err = turnByRequest(ctx, q, conv, clientRequestID)
		return err
	}); err != nil {
		return ports.PromptOut{}, noKey(err)
	}
	if existing != nil {
		if err := s.d.Draft.RetryExactText(ctx, *existing); err != nil {
			return ports.PromptOut{}, mayHaveSent(composerdraft.PendingCorrection(err))
		}
		out, err := o.d.Prompts.AnswerForTurn(ctx, *existing)
		if err != nil {
			return ports.PromptOut{}, mayHaveSent(err)
		}
		return out, nil
	}
	run, err := o.SubmitGates(ctx, botID, *bot, conv)
	if err != nil {
		return ports.PromptOut{}, noKey(err)
	}
	client, err := o.d.Runs.ClientForRun(ctx, run)
	if err != nil {
		return ports.PromptOut{}, noKey(err)
	}
	pane, ok := composerdraft.PaneOf(run)
	if !ok {
		return ports.PromptOut{}, noKey(NotAttemptedError(run.ID, "no_pane_to_type_into", true))
	}
	p := s.d.Panes.DraftPane(client)
	state, now, authorized, err := s.d.Draft.ReadDraft(ctx, p, pane, bot.Kind)
	if err != nil {
		return ports.PromptOut{}, noKey(composerdraft.Unreadable(run))
	}
	switch state {
	case composer.BoxEmpty:
		return ports.PromptOut{}, noKey(composerdraft.Refusal("draft_gone", run, false, bot.Kind, nil))
	case composer.BoxUnready:
		return ports.PromptOut{}, noKey(s.d.Draft.NotAComposer(bot.Kind, run, authorized))
	case composer.BoxNonEmpty:
	}
	if !composerdraft.SameDraft(expectToken, run.ID, pane, now) {
		var fresh *string
		if _, d, _, err := s.d.Draft.ReadDraft(ctx, p, pane, bot.Kind); err == nil {
			fresh = d
		}
		return ports.PromptOut{}, noKey(composerdraft.Refusal("draft_changed", run, true, bot.Kind, fresh))
	}
	draft := *now
	proof, err := s.d.Draft.DraftProof(ctx, p, run, *bot, pane, draft)
	if err != nil {
		return ports.PromptOut{}, noKey(err)
	}
	var offset uint64
	if proof.Kind == delivery.ProofTranscript {
		offset, err = delivery.TranscriptLen(ctx, s.d.Draft.Files, proof.Path)
		if err != nil {
			return ports.PromptOut{}, noKey(NotAttemptedError(run.ID, "transcript_unreadable", true))
		}
	}
	checkpoint := composerdraft.ProofCheckpoint(proof, offset)
	s.race("draft_before_turn_tx", botID)
	turnID, msgID := db.NewULID(), db.NewULID()
	if err := o.d.Store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, draftTurnSQL, turnID, conv, run.ID, clientRequestID, db.Now(), draft, checkpoint); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, draftMsgSQL, msgID, conv, turnID, draft, db.Now())
		return err
	}); err != nil {
		return ports.PromptOut{}, noKey(err)
	}
	if err := o.d.Prompts.d.Turns.TurnChanged(ctx, ports.TurnID(turnID)); err != nil {
		slog.Warn("turn_changed after a draft submission failed", "turn", turnID, "error", err)
	}
	beforeKey := MaintenanceRefusal(ctx, o.d.Maintenance, AdmissionGated)
	if beforeKey == nil {
		if err := s.markPaneTyped(ctx, run.ID); err != nil {
			beforeKey = NotAttemptedError(run.ID, "pane_typed_unwritable", true)
		}
	}
	if beforeKey != nil {
		return s.withdrawUnsubmitted(ctx, botID, run, turnID, msgID, beforeKey)
	}
	s.race("draft_before_enter", botID)
	finalState, fresh, finalSnap, err := s.d.Draft.ReadDraft(ctx, p, pane, bot.Kind)
	if err != nil {
		return s.withdrawUnsubmitted(ctx, botID, run, turnID, msgID, composerdraft.Unreadable(run))
	}
	switch finalState {
	case composer.BoxUnready:
		return s.withdrawUnsubmitted(ctx, botID, run, turnID, msgID, s.d.Draft.NotAComposer(bot.Kind, run, finalSnap))
	case composer.BoxEmpty:
		return s.withdrawUnsubmitted(ctx, botID, run, turnID, msgID, composerdraft.Refusal("draft_gone", run, false, bot.Kind, nil))
	case composer.BoxNonEmpty:
	}
	sameComposer := composerdraft.SameSnapshot(bot.Kind, authorized, finalSnap) && composerdraft.SameDraft(expectToken, run.ID, pane, fresh)
	sameAuthority := s.d.Draft.PlannedAuthorityMatches(ctx, run, &proof)
	if !sameComposer || !sameAuthority {
		return s.withdrawUnsubmitted(ctx, botID, run, turnID, msgID, composerdraft.Refusal("draft_changed", run, true, bot.Kind, fresh))
	}
	var res delivery.Delivered
	var exact *string
	var resErr error
	if err := p.SendKeys(ctx, pane, delivery.SubmitEnter.Keys()); err != nil {
		if _, still, _, rerr := s.d.Draft.ReadDraft(ctx, p, pane, bot.Kind); rerr == nil && still != nil && *still == draft {
			out, un := o.d.Prompts.RetractUnsentTurn(ctx, botID, turnID, msgID)
			switch {
			case un != nil:
				return ports.PromptOut{}, mayHaveSent(o.d.Prompts.Answer(un, run.ID, turnID, msgID, unsentDraft))
			case out == AlreadySettled:
				answer, aerr := o.d.Prompts.AnswerForTurnID(ctx, turnID)
				if aerr != nil {
					return ports.PromptOut{}, mayHaveSent(aerr)
				}
				return answer, nil
			}
			return ports.PromptOut{}, mayHaveSent(lcUpstream(fmt.Sprintf("herdr refused the Enter key; the draft is still in the composer: %v", err)))
		}
		resErr = err
	} else {
		s.race("draft_after_enter", botID)
		res, exact, resErr = s.d.Draft.Confirm(ctx, p, run, *bot, pane, proof, offset, draft)
	}
	outcome := "unknown"
	rec := stop.DeliveryRecord{Stored: "unknown"}
	var correction error
	switch {
	case resErr == nil && (res.Kind == delivery.Submitted || res.Kind == delivery.Unverified):
		switch {
		case exact != nil:
			correction = s.d.Draft.RecordExactText(ctx, turnID, msgID, *exact)
		case proof.Kind == delivery.ProofTranscript:
			correction = errors.New("session log did not contain a non-blank new user message")
		}
		outcome = "unverified"
		if res.Kind == delivery.Submitted {
			outcome = "ok"
		}
		rec, _ = res.Record()
	case resErr == nil:
		slog.Warn("submitting the draft could not be proven", "bot", botID, "outcome", res.Reason)
		correction = s.d.Draft.ClearProofCheckpoint(ctx, turnID)
	default:
		slog.Warn("submitting the draft: result unknown", "bot", botID, "error", resErr)
		correction = s.d.Draft.ClearProofCheckpoint(ctx, turnID)
	}
	if correction == nil {
		o.d.Prompts.PublishPromptMessage(ctx, botID, msgID)
	}
	written := o.d.Owed.Delivered(ctx, ports.BotID(botID), ports.TurnID(turnID), rec)
	if outcome == "ok" || outcome == "unverified" {
		o.d.Watch.ArmStall(ctx, ports.RunID(run.ID), ports.BotID(botID), ports.TurnID(turnID))
		o.d.Watch.ArmProgress(ctx, ports.RunID(run.ID), ports.BotID(botID), ports.TurnID(turnID))
	}
	if written != nil {
		return ports.PromptOut{}, mayHaveSent(o.uncommitted(run.ID, turnID, msgID, outcome, written))
	}
	if correction != nil {
		return ports.PromptOut{}, mayHaveSent(composerdraft.PendingCorrection(correction))
	}
	return ports.PromptOut{TurnID: turnID, MessageID: msgID, Delivery: outcome}, nil
}
