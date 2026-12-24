package patrol

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

type AssignRequest struct {
	TargetBotID     string
	Text            string
	ClientRequestID string
	SourceTurnID    *string
	Ownership       []string
	FollowUpOf      *string
	ExpectsReview   bool
	ReviewRole      *store.Role
	Actor           *store.Role
	Ack             bool
	ReplyTo         *string
}

func (r AssignRequest) replyIsSet() bool {
	return r.Ack || (r.ReplyTo != nil && strings.TrimSpace(*r.ReplyTo) != "")
}

func sorted(v []string) []string {
	out := slices.Clone(v)
	slices.Sort(out)
	return out
}

func roleOr(r *store.Role, def string) string {
	if r == nil {
		return def
	}
	return r.AsStr()
}

func (s *Service) assignment(ctx context.Context, read func(q db.CoreConn) (*supervisorinbox.Assignment, error)) (*supervisorinbox.Assignment, error) {
	var a *supervisorinbox.Assignment
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		a, err = read(q)
		return err
	})
	if err != nil {
		return nil, up(err)
	}
	return a, nil
}

func (s *Service) Assign(ctx context.Context, in AssignRequest) (map[string]any, error) {
	if strings.TrimSpace(in.ClientRequestID) == "" {
		return nil, bad("client_request_id must not be empty")
	}
	if strings.TrimSpace(in.Text) == "" {
		return nil, bad("text must not be empty")
	}
	if chars := utf8.RuneCountInString(in.Text); chars > delivery.MaxProvableChars {
		return nil, &ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{
			"error": "text_too_long", "max_chars": delivery.MaxProvableChars, "chars": chars, "sent": false,
		}}
	}
	unlock, err := s.d.Lock.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()

	existing, err := s.assignment(ctx, func(q db.CoreConn) (*supervisorinbox.Assignment, error) {
		return supervisorinbox.AssignmentByCRID(ctx, q, in.ClientRequestID)
	})
	if err != nil {
		return nil, err
	}
	if existing != nil {
		if err := sameAssignment(*existing, in); err != nil {
			return nil, err
		}
		return existing.ToJSON(), nil
	}

	sup, err := store.GetOrInit(ctx, s.d.Store)
	if err != nil {
		return nil, up(err)
	}
	if sup.BotID == nil {
		return nil, notConfigured()
	}
	managerID := *sup.BotID
	targetRole, err := store.RoleOfBot(ctx, s.d.Store, in.TargetBotID)
	if err != nil {
		return nil, up(err)
	}
	if targetRole != nil {
		return s.handover(ctx, managerID, *targetRole, in)
	}
	if in.replyIsSet() {
		return nil, bad("ack / reply_to only apply to a handover between AGM roles")
	}
	target, err := s.bot(ctx, in.TargetBotID)
	if err != nil {
		return nil, err
	}
	if target == nil {
		return nil, botNotFound()
	}

	src, err := s.sourceOf(ctx, managerID, in.SourceTurnID, in.Text, in.Actor)
	if err != nil {
		return nil, err
	}
	requestID, err := store.UpsertRequest(ctx, s.d.Store, src.source, src.key, src.text)
	if err != nil {
		return nil, up(err)
	}
	conflicts, err := s.OwnershipConflicts(ctx, in.Ownership, nil)
	if err != nil {
		return nil, err
	}

	var reviewRole *string
	if in.ReviewRole != nil {
		r := in.ReviewRole.AsStr()
		reviewRole = &r
	}
	a, err := store.InsertAssignmentLinked(ctx, s.d.Store, store.NewAssignment{
		RequestID:     &requestID,
		TargetBotID:   in.TargetBotID,
		ClientRequest: in.ClientRequestID,
		Text:          in.Text,
		Ownership:     in.Ownership,
		FollowUpOf:    in.FollowUpOf,
		ExpectsReview: in.ExpectsReview,
		ReviewRole:    reviewRole,
	})
	if err != nil {
		return nil, up(err)
	}
	if a == nil {
		return nil, up(errors.New("the assignment just inserted could not be read back"))
	}
	if in.FollowUpOf != nil {
		if err := store.LinkFollowup(ctx, s.d.Store, *in.FollowUpOf, a.ID); err != nil {
			return nil, up(err)
		}
	}
	s.d.Controller.Dispatch(ctx, a.ID)
	if err := s.d.Judge.ScheduleAssignment(ctx, a.ID); err != nil {
		slog.Warn("the assignment was not handed to the judge", "assignment", a.ID, "error", err)
	}
	now, err := s.assignment(ctx, func(q db.CoreConn) (*supervisorinbox.Assignment, error) {
		return supervisorinbox.AssignmentByID(ctx, q, a.ID)
	})
	if err != nil {
		return nil, err
	}
	if now != nil {
		a = now
	}
	s.d.Emit("supervisor_changed", map[string]any{"assignment_id": a.ID, "status": a.Status})
	out := a.ToJSON()
	out["ownership_conflicts"] = conflicts
	return out, nil
}

func sameAssignment(a supervisorinbox.Assignment, in AssignRequest) error {
	if a.TargetBotID != in.TargetBotID {
		return ports.NewLcConflict("client_request_id already used for another bot", map[string]any{
			"assignment_id": a.ID, "target_bot_id": a.TargetBotID,
		})
	}
	if a.Text != in.Text {
		return ports.NewLcConflict("client_request_id already used with different text", map[string]any{
			"assignment_id": a.ID, "reason": "text_mismatch",
		})
	}
	haveRole := "responder"
	if a.ReviewRole != nil {
		haveRole = *a.ReviewRole
	}
	var field string
	switch {
	case (a.ExpectsReview != 0) != in.ExpectsReview:
		field = "expects_review"
	case !slices.Equal(sorted(a.Ownership()), sorted(in.Ownership)):
		field = "ownership"
	case haveRole != roleOr(in.ReviewRole, "responder"):
		field = "review_role"
	default:
		return nil
	}
	return ports.NewLcConflict("client_request_id already used with different settings", map[string]any{
		"assignment_id": a.ID, "reason": "assignment_request_mismatch", "field": field,
	})
}

func (s *Service) handover(ctx context.Context, managerID string, targetRole store.Role, in AssignRequest) (map[string]any, error) {
	if (in.Actor != nil && *in.Actor == targetRole) ||
		(in.TargetBotID == managerID && in.Actor == nil && targetRole == store.RolePatrol) {
		return nil, bad("the supervisor cannot assign work to itself")
	}
	from := &managerID
	if in.Actor != nil {
		id, err := store.BotForRole(ctx, s.d.Store, *in.Actor)
		if err != nil {
			return nil, up(err)
		}
		from = id
	}
	if from == nil {
		return nil, ports.NewLcConflict("that AGM role has no bot", map[string]any{"reason": "role_not_configured"})
	}
	out, err := responder.Queue(ctx, s.d.Store, responder.Emit(s.d.Emit), targetRole, responder.Incoming{
		TargetBotID:     in.TargetBotID,
		FromBotID:       *from,
		Text:            in.Text,
		ClientRequestID: &in.ClientRequestID,
		Attachments:     []string{},
		Verified:        in.Actor != nil,
		Via:             "assignment",
		Mark:            responder.ReplyMark{Ack: in.Ack, ReplyTo: in.ReplyTo},
	})
	if err != nil {
		return nil, err
	}
	out["kind"] = "handover"
	out["expects_review"] = in.ExpectsReview
	return out, nil
}

func (s *Service) OwnershipConflicts(ctx context.Context, paths []string, ignoreAssignment *string) ([]any, error) {
	out := []any{}
	if len(paths) == 0 {
		return out, nil
	}
	open, err := s.unsettled(ctx)
	if err != nil {
		return nil, err
	}
	for _, other := range open {
		if ignoreAssignment != nil && other.ID == *ignoreAssignment {
			continue
		}
		held := other.Ownership()
		var overlap []string
		for _, p := range paths {
			if slices.ContainsFunc(held, func(h string) bool { return overlaps(p, h) }) {
				overlap = append(overlap, p)
			}
		}
		if len(overlap) > 0 {
			out = append(out, map[string]any{
				"assignment_id": other.ID,
				"target_bot_id": other.TargetBotID,
				"status":        other.Status,
				"paths":         overlap,
			})
		}
	}
	return out, nil
}

func (s *Service) unsettled(ctx context.Context) ([]supervisorinbox.Assignment, error) {
	var open []supervisorinbox.Assignment
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		open, err = supervisorinbox.UnsettledAssignments(ctx, q)
		return err
	})
	if err != nil {
		return nil, up(err)
	}
	return open, nil
}

func overlaps(a, b string) bool {
	a, b = strings.TrimRight(a, "/"), strings.TrimRight(b, "/")
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func (s *Service) CheckAssignable(ctx context.Context, targetBotID string) error {
	role, err := store.RoleOfBot(ctx, s.d.Store, targetBotID)
	if err != nil {
		return up(err)
	}
	if role != nil {
		return bad("an AGM role cannot be the target of an assignment; hand over through the role queue")
	}
	bot, err := s.bot(ctx, targetBotID)
	if err != nil {
		return err
	}
	if bot == nil {
		return botNotFound()
	}
	return nil
}

type assignSource struct {
	source string
	key    *string
	text   string
}

func (s *Service) firstString(ctx context.Context, stmt string, args ...any) (*string, error) {
	var out *string
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var v string
			if err := rows.Scan(db.StrictDests(&v)...); err != nil {
				return err
			}
			out = &v
		}
		return rows.Err()
	})
	if err != nil {
		return nil, up(err)
	}
	return out, nil
}

func (s *Service) conversations(ctx context.Context, bots ...string) ([]any, error) {
	var out []any
	for _, id := range bots {
		conv, err := db.EnsureConversationID(ctx, s.d.Store, id)
		if err != nil {
			return nil, up(err)
		}
		out = append(out, conv)
	}
	return out, nil
}

func (s *Service) claimedTurn(ctx context.Context, managerID, turnID string, actor *store.Role, actorBot *string) (*string, error) {
	bots := []string{managerID}
	if actorBot != nil {
		bots = []string{*actorBot}
	} else {
		id, err := store.BotForRole(ctx, s.d.Store, store.RoleResponder)
		if err != nil {
			return nil, up(err)
		}
		if id != nil {
			bots = append(bots, *id)
		}
	}
	convs, err := s.conversations(ctx, bots...)
	if err != nil {
		return nil, err
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(convs)), ",")
	owned, err := s.firstString(ctx, "SELECT id FROM turns WHERE id=? AND conversation_id IN ("+marks+")", append([]any{turnID}, convs...)...)
	if err != nil {
		return nil, err
	}
	if owned == nil {
		return nil, bad("source_turn_id is not a turn of " + roleOr(actor, "the supervisor"))
	}
	return &turnID, nil
}

func (s *Service) currentTurn(ctx context.Context, botID string) (*string, error) {
	run, err := s.activeRun(ctx, botID)
	if err != nil || run == nil {
		return nil, err
	}
	var turn *db.Turn
	if err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		turn, err = db.InFlightTurn(ctx, q, run.ID)
		return err
	}); err != nil {
		return nil, up(err)
	}
	if turn == nil {
		return nil, nil
	}
	return &turn.ID, nil
}

func (s *Service) sourceOf(ctx context.Context, managerID string, sourceTurnID *string, text string, actor *store.Role) (assignSource, error) {
	var none assignSource
	var actorBot *string
	if actor != nil {
		id, err := store.BotForRole(ctx, s.d.Store, *actor)
		if err != nil {
			return none, up(err)
		}
		actorBot = id
	}
	var turnID *string
	var err error
	claimed := ""
	if sourceTurnID != nil {
		claimed = strings.TrimSpace(*sourceTurnID)
	}
	switch {
	case claimed != "":
		turnID, err = s.claimedTurn(ctx, managerID, claimed, actor, actorBot)
	case actorBot != nil:
		turnID, err = s.currentTurn(ctx, *actorBot)
	}
	if err != nil {
		return none, err
	}
	if turnID == nil {
		return assignSource{source: "assignment_text_fallback", text: text}, nil
	}
	userText, err := s.firstString(ctx, "SELECT content FROM messages WHERE turn_id=? AND role='user' ORDER BY created_at ASC LIMIT 1", *turnID)
	if err != nil {
		return none, err
	}
	if userText != nil && strings.TrimSpace(*userText) != "" {
		return assignSource{source: "manager_turn", key: turnID, text: *userText}, nil
	}
	return assignSource{source: "assignment_text_fallback", key: turnID, text: text}, nil
}
