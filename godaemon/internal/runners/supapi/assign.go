package supapi

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const revokeRecheck = 10 * time.Second

const turnStatusSQL = "SELECT status FROM turns WHERE id=?"

type assignIn struct {
	TargetBotID     string   `json:"target_bot_id"`
	Text            string   `json:"text"`
	ClientRequestID string   `json:"client_request_id"`
	SourceTurnID    *string  `json:"source_turn_id"`
	Ownership       []string `json:"ownership" serde:"default"`
	Kind            *string  `json:"kind"`
	ExpectsReview   *bool    `json:"expects_review"`
	ReviewRole      *string  `json:"review_role"`
	Ack             bool     `json:"ack" serde:"default"`
	ReplyTo         *string  `json:"reply_to"`
}

func (b assignIn) expectsReview() bool {
	if b.ExpectsReview != nil {
		return *b.ExpectsReview
	}
	return b.Kind == nil || *b.Kind != "notice"
}

type reviewIn struct {
	Decision          string   `json:"decision"`
	Actor             *string  `json:"actor"`
	Source            *string  `json:"source"`
	Reason            *string  `json:"reason"`
	Evidence          *string  `json:"evidence"`
	FollowupText      *string  `json:"followup_text"`
	FollowupRequestID *string  `json:"followup_request_id"`
	FollowupBotID     *string  `json:"followup_bot_id"`
	Ownership         []string `json:"ownership" serde:"default"`
}

func textTooLong(chars int) error {
	return unprocessable(map[string]any{"error": "text_too_long", "max_chars": maxProvableChars, "chars": chars, "sent": false})
}

func postAssignment(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Controller == nil || rt.Emit == nil {
		return nil, notWired("assignments")
	}
	var b assignIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	crid, err := validateRequestID("client_request_id", b.ClientRequestID)
	if err != nil {
		return nil, err
	}
	if err := boundedOwnership(b.Ownership); err != nil {
		return nil, err
	}
	if b.Kind != nil && *b.Kind != "task" && *b.Kind != "notice" {
		return nil, bad("kind must be task | notice")
	}
	proof := proofOf(r)
	actor, err := responder.ActorRole(ctx, rt.Store, proof)
	if err != nil {
		return nil, err
	}
	plain, err := responder.DeclaredPlainBot(ctx, rt.Store, proof)
	if err != nil {
		return nil, err
	}
	if plain != nil {
		return plainBotNotice(ctx, rt, b, *plain, crid)
	}
	reviewRole := actor
	if raw, ok := trimmedNonEmpty(b.ReviewRole); ok {
		parsed, ok := store.ParseRole(raw)
		if !ok {
			return nil, bad("review_role must be patrol | responder")
		}
		reviewRole = &parsed
	}
	return rt.Controller.Assign(ctx, AssignRequest{
		TargetBotID:     b.TargetBotID,
		Text:            b.Text,
		ClientRequestID: crid,
		SourceTurnID:    b.SourceTurnID,
		Ownership:       nonNilStrings(b.Ownership),
		ExpectsReview:   b.expectsReview(),
		ReviewRole:      reviewRole,
		Actor:           actor,
		Ack:             b.Ack,
		ReplyTo:         b.ReplyTo,
	})
}

func plainBotNotice(ctx context.Context, rt *Runtime, b assignIn, bot, crid string) (map[string]any, error) {
	toRole, err := store.RoleOfBot(ctx, rt.Store, b.TargetBotID)
	if err != nil {
		return nil, up(err)
	}
	if b.expectsReview() || toRole == nil {
		return nil, responder.PlainBotForbidden(bot, "一般 bot 只能對 AGM 角色 bot 送 notice（kind=notice）；派工與要驗收的交辦只給 AGM 角色或使用者")
	}
	if strings.TrimSpace(b.Text) == "" {
		return nil, bad("text must not be empty")
	}
	if chars := utf8.RuneCountInString(b.Text); chars > maxProvableChars {
		return nil, textTooLong(chars)
	}
	in := responder.Incoming{
		TargetBotID:     b.TargetBotID,
		FromBotID:       bot,
		Text:            b.Text,
		ClientRequestID: &crid,
		Attachments:     []string{},
		Verified:        true,
		Via:             "assignment",
		Mark:            responder.ReplyMark{Ack: b.Ack, ReplyTo: b.ReplyTo},
	}
	emit := responder.Emit(rt.Emit)
	out, err := responder.Intercept(ctx, rt.Store, emit, in)
	if err != nil {
		return nil, err
	}
	if out == nil {
		role, err := store.RoleOfBot(ctx, rt.Store, b.TargetBotID)
		if err != nil {
			return nil, up(err)
		}
		if role == nil {
			return nil, notFound("bot")
		}
		if out, err = responder.Queue(ctx, rt.Store, emit, *role, in); err != nil {
			return nil, err
		}
	}
	out["kind"] = "handover"
	out["expects_review"] = false
	return out, nil
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func decisionStatus(decision string) (string, bool) {
	switch decision {
	case "accept":
		return "completed", true
	case "block":
		return "blocked", true
	case "followup":
		return "superseded", true
	case "fail":
		return "failed", true
	case "cancel":
		return "cancelled", true
	}
	return "", false
}

func sortedCopy(v []string) []string {
	out := append([]string{}, v...)
	slices.Sort(out)
	return out
}

func postReview(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Reads == nil || rt.Controller == nil || rt.Turns == nil || rt.Lock == nil || rt.Emit == nil {
		return nil, notWired("review")
	}
	id := r.PathValue("id")
	var b reviewIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	verified, err := responder.ActorRole(ctx, rt.Store, proofOf(r))
	if err != nil {
		return nil, err
	}
	for _, f := range []struct {
		label string
		value *string
		max   int
	}{
		{"reason", b.Reason, maxNoteChars},
		{"evidence", b.Evidence, maxNoteChars},
		{"actor", b.Actor, maxLabelChars},
		{"source", b.Source, maxLabelChars},
		{"followup_bot_id", b.FollowupBotID, maxLabelChars},
	} {
		if err := bounded(f.label, deref(f.value), f.max); err != nil {
			return nil, err
		}
	}
	if c, ok := trimmedNonEmpty(b.FollowupRequestID); ok {
		if _, err := validateRequestID("followup_request_id", c); err != nil {
			return nil, err
		}
	}
	if err := boundedOwnership(b.Ownership); err != nil {
		return nil, err
	}
	if b.FollowupText != nil {
		if chars := utf8.RuneCountInString(*b.FollowupText); chars > maxProvableChars {
			return nil, textTooLong(chars)
		}
	}
	release, err := rt.Lock.Lock(ctx)
	if err != nil {
		return nil, err
	}
	locked := true
	unlock := func() {
		if locked {
			locked = false
			release()
		}
	}
	defer unlock()
	toStatus, ok := decisionStatus(b.Decision)
	if !ok {
		return nil, bad("decision must be one of accept | block | followup | fail | cancel")
	}
	a, err := assignmentByID(ctx, rt.Store, id)
	if err != nil {
		return nil, up(err)
	}
	if a == nil {
		return nil, notFound("assignment")
	}
	if a.Status == toStatus && a.ReviewDecision != nil && *a.ReviewDecision == b.Decision {
		return idempotentReview(ctx, rt, *a, b)
	}
	if !a.IsOpen() {
		return nil, conflict("assignment is already closed; create a follow-up assignment instead of re-deciding this one", map[string]any{
			"assignment_id": a.ID, "status": a.Status, "reason": "already_closed",
		})
	}
	if a.IsExecuting() && b.Decision != "cancel" {
		return nil, conflict("assignment has not finished executing; only cancel applies while it is in flight", map[string]any{
			"assignment_id": a.ID, "status": a.Status, "reason": "still_executing",
		})
	}
	actor := decisionActor(verified, b.Actor)
	source := "api"
	if b.Source != nil {
		source = *b.Source
	}
	var stillRunning *string
	if b.Decision == "cancel" {
		switch a.Status {
		case "delivered":
			s := "the turn is still running; cancelling stops tracking it, it does not stop the bot"
			stillRunning = &s
		case "unknown":
			s := "delivery was never confirmed: this work may or may not be running. Cancelling records your decision; it does not un-send the prompt and does not abort a turn."
			stillRunning = &s
		}
	}
	var spec *store.FollowupSpec
	ownership := b.Ownership
	if len(ownership) == 0 {
		ownership = a.Ownership()
	}
	if b.Decision == "followup" {
		text, ok := trimmedNonEmpty(b.FollowupText)
		if !ok {
			return nil, bad("followup needs followup_text")
		}
		crid, ok := trimmedNonEmpty(b.FollowupRequestID)
		if !ok {
			return nil, bad("followup needs a stable followup_request_id")
		}
		target := a.TargetBotID
		if b.FollowupBotID != nil {
			target = *b.FollowupBotID
		}
		if err := rt.Controller.CheckAssignable(ctx, target); err != nil {
			return nil, err
		}
		spec = &store.FollowupSpec{TargetBotID: target, ClientRequestID: crid, Text: text, Ownership: nonNilStrings(ownership), RequestID: a.RequestID}
	}
	var evidence *string
	switch {
	case b.Evidence != nil && stillRunning != nil:
		s := *b.Evidence + "｜" + *stillRunning
		evidence = &s
	case stillRunning != nil:
		evidence = stillRunning
	default:
		evidence = b.Evidence
	}
	decided, err := store.ReviewWithFollowup(ctx, rt.Store, a.ID, a.Status, b.Decision, actor, source, b.Reason, evidence, spec)
	if err != nil {
		var taken *store.FollowupIDTaken
		if asErr(err, &taken) {
			return nil, conflict("followup_request_id already belongs to another assignment; pick a new id", map[string]any{
				"reason": "followup_request_id_taken", "client_request_id": taken.ClientRequestID, "assignment_id": taken.AssignmentID,
			})
		}
		return nil, up(err)
	}
	if decided == nil {
		now, err := assignmentByID(ctx, rt.Store, id)
		if err != nil {
			return nil, up(err)
		}
		var status, by, decision any
		if now != nil {
			status, by, decision = now.Status, strOrNil(now.ReviewedBy), strOrNil(now.ReviewDecision)
		}
		return nil, conflict("the assignment was decided by someone else first; nothing was written", map[string]any{
			"reason": "decided_concurrently", "assignment_id": id, "status": status, "decided_by": by, "decision": decision,
		})
	}
	updated := decided.Updated
	var revokedTurn, revokePending *string
	if (updated.Status == "cancelled" || updated.Status == "superseded" || updated.Status == "failed") && updated.TurnID != nil {
		revokedTurn, revokePending = revokeWithdrawn(ctx, rt, updated, *updated.TurnID, stillRunning, b.Evidence, evidence, decided.ReviewID)
	}
	if decided.Followup != nil {
		rt.Controller.Dispatch(ctx, decided.Followup.ID)
	}
	unlock()
	var followup map[string]any
	if decided.Followup != nil {
		f, err := assignmentByID(ctx, rt.Store, decided.Followup.ID)
		if err != nil {
			return nil, up(err)
		}
		if f != nil {
			followup = f.ToJSON()
		}
	}
	rt.Emit("supervisor_changed", map[string]any{"assignment_id": updated.ID, "status": updated.Status})
	out := updated.ToJSON()
	reviews, err := rt.Reads.Reviews(ctx, updated.ID)
	if err != nil {
		return nil, up(err)
	}
	out["reviews"] = nonNilReviews(reviews)
	if followup != nil {
		out["followup"] = followup
	}
	if revokedTurn != nil {
		out["revoked_turn_id"] = *revokedTurn
	}
	if revokePending != nil {
		out["revoke_pending_turn_id"] = *revokePending
		out["revoke_pending"] = "排著的那一則這一刻撤不成（讀不到交辦或寫不進去）；它不會被送出——送出前會再判斷一次，讀得到就撤。"
	}
	if revokedTurn == nil && stillRunning != nil {
		out["warning"] = *stillRunning
		out["may_still_be_running"] = true
	}
	return out, nil
}

func revokeWithdrawn(ctx context.Context, rt *Runtime, updated supervisorinbox.Assignment, tid string, stillRunning, rawEvidence, evidence *string, reviewID string) (*string, *string) {
	var revoked, pending *string
	why, err := rt.Turns.AssignmentWithdrawal(ctx, tid)
	if err != nil {
		slog.Warn("讀不到交辦是否已撤回：排著的那一則這一刻撤不成，交給 flush", "assignment", updated.ID, "turn", tid, "error", err)
		if turnStillQueued(ctx, rt, tid) {
			t := tid
			pending = &t
		}
	}
	if err == nil && why != nil {
		ok, rerr := rt.Turns.RevokeQueuedTurn(ctx, tid, *why)
		switch {
		case rerr != nil:
			slog.Error("could not revoke the withdrawn assignment's queued turn", "assignment", updated.ID, "turn", tid, "error", rerr)
			t := tid
			pending = &t
		case ok:
			t := tid
			revoked = &t
			if stillRunning != nil {
				note := "排隊中的 turn " + tid + " 已撤回，沒有送出"
				amended := note
				if rawEvidence != nil {
					amended = *rawEvidence + "｜" + note
				}
				if _, aerr := rt.Reads.AmendReviewEvidence(ctx, reviewID, evidence, &amended); aerr != nil {
					slog.Warn("could not correct the audit evidence after revoking the queued turn", "assignment", updated.ID, "error", aerr)
				}
			}
		}
	}
	if pending != nil {
		rt.Turns.ScheduleFlushRetry(updated.TargetBotID, revokeRecheck)
	}
	return revoked, pending
}

func turnStillQueued(ctx context.Context, rt *Runtime, tid string) bool {
	queued := true
	_ = rt.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, turnStatusSQL, tid)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			queued = false
			return rows.Err()
		}
		var s *string
		if err := rows.Scan(db.StrictDests(&s)...); err != nil {
			return err
		}
		queued = s != nil && *s == "queued"
		return nil
	})
	return queued
}

func idempotentReview(ctx context.Context, rt *Runtime, a supervisorinbox.Assignment, b reviewIn) (map[string]any, error) {
	if b.Decision == "followup" {
		var f *supervisorinbox.Assignment
		if a.FollowupAssignmentID != nil {
			var err error
			if f, err = assignmentByID(ctx, rt.Store, *a.FollowupAssignmentID); err != nil {
				return nil, up(err)
			}
		}
		identical := false
		if f != nil {
			requested := b.Ownership
			if len(requested) == 0 {
				requested = a.Ownership()
			}
			target := a.TargetBotID
			if b.FollowupBotID != nil {
				target = *b.FollowupBotID
			}
			identical = b.FollowupRequestID != nil && strings.TrimSpace(*b.FollowupRequestID) == f.ClientRequestID &&
				b.FollowupText != nil && strings.TrimSpace(*b.FollowupText) == f.Text &&
				target == f.TargetBotID &&
				slices.Equal(sortedCopy(requested), sortedCopy(f.Ownership()))
		}
		if !identical {
			return nil, conflict("this assignment already has a different continuation", map[string]any{
				"reason": "followup_mismatch", "followup_assignment_id": strOrNil(a.FollowupAssignmentID),
			})
		}
	}
	out := a.ToJSON()
	reviews, err := rt.Reads.Reviews(ctx, a.ID)
	if err != nil {
		return nil, up(err)
	}
	out["reviews"] = nonNilReviews(reviews)
	out["idempotent"] = true
	return out, nil
}

func nonNilReviews(v []map[string]any) []map[string]any {
	if v == nil {
		return []map[string]any{}
	}
	return v
}
