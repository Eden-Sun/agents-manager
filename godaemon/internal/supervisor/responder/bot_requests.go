package responder

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/persona"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	dedupeBucketSecs = 600
	isoLayout        = "2006-01-02T15:04:05.000Z"
)

type Emit func(kind string, payload map[string]any)

type ReplyMark struct {
	Ack     bool
	ReplyTo *string
}

type Incoming struct {
	TargetBotID     string
	FromBotID       string
	Text            string
	ClientRequestID *string
	Attachments     []string
	Verified        bool
	Via             string
	Mark            ReplyMark
}

type Proof struct {
	BotIDHeader *string
	TokenHeader *string
}

type dbBots struct{ s *db.CoreStore }

func (d dbBots) BotByID(ctx context.Context, id string) (BotRecord, bool, error) {
	var b BotRecord
	var ok bool
	err := d.s.Read(func(q db.CoreConn) error {
		var err error
		b, ok, err = store.LookupBot(ctx, q, id)
		return err
	})
	return b, ok, err
}

func Recipient(target store.Role, sender *store.Role) (store.Role, bool) {
	if sender == nil {
		return store.RoleResponder, true
	}
	if *sender == target {
		return 0, false
	}
	return target, true
}

func Fingerprint(to store.Role, targetBotID, text string, attachments []string) (string, error) {
	if attachments == nil {
		attachments = []string{}
	}
	canon, err := serdejson.MarshalSortedString(map[string]any{
		"to":          to.AsStr(),
		"target":      targetBotID,
		"text":        text,
		"attachments": attachments,
	})
	if err != nil {
		return "", err
	}
	return persona.Hash(canon), nil
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && a < 0 {
		q--
	}
	return q
}

func EventKey(from string, crid *string, fingerprint string, anchorUnix int64) string {
	if c := trimmedPtr(crid); c != "" {
		return fmt.Sprintf("bot_request:%s:crid:%s", from, c)
	}
	return fmt.Sprintf("bot_request:%s:fp:%s:%d", from, fingerprint, floorDiv(anchorUnix, dedupeBucketSecs))
}

func windowAnchor(ctx context.Context, s *db.CoreStore, fromBotID, fingerprint string, nowUnix int64) int64 {
	since := time.Unix(nowUnix-dedupeBucketSecs, 0).UTC().Format(isoLayout)
	var at *string
	err := s.Read(func(q db.CoreConn) error {
		var err error
		at, err = store.OpenRequestCreatedAt(ctx, q, store.SupervisorID, fromBotID, fingerprint, since)
		return err
	})
	if err != nil {
		slog.Warn("could not look for an open bot_request to anchor the dedupe window; using now", "error", err)
		return nowUnix
	}
	if at == nil {
		return nowUnix
	}
	t, ok := rstime.ParseRFC3339(*at)
	if !ok {
		slog.Warn("bot_request 的 created_at 解不開，去重視窗退回「現在」（#442 的錨點失效）", "created_at", *at)
		return nowUnix
	}
	sec, _ := t.Split()
	return sec
}

func quietReason(ctx context.Context, s *db.CoreStore, from string, sender *store.Role, toBot *string, mark ReplyMark) (*string, *bool, error) {
	replyTo := trimmedPtrOrNil(mark.ReplyTo)
	var matched *bool
	if replyTo != nil {
		var event, assignment int64
		err := s.Read(func(q db.CoreConn) error {
			var err error
			var senderStr *string
			if sender != nil {
				v := sender.AsStr()
				senderStr = &v
			}
			toBotStr := ""
			if toBot != nil {
				toBotStr = *toBot
			}
			event, err = store.QuietInboxEventMatches(ctx, q, store.SupervisorID, *replyTo, from, toBotStr, senderStr)
			if err != nil {
				return err
			}
			assignment, err = store.QuietAssignmentMatches(ctx, q, store.SupervisorID, *replyTo, from)
			return err
		})
		if err != nil {
			return nil, nil, &ports.LcError{Kind: ports.LcUpstream, Cause: err}
		}
		m := event+assignment > 0
		matched = &m
	}
	var reason *string
	switch {
	case mark.Ack:
		r := "ack"
		reason = &r
	case matched != nil && *matched:
		r := "reply"
		reason = &r
	}
	return reason, matched, nil
}

func SenderVerified(ctx context.Context, bots BotLookup, token *string, from string) bool {
	if token == nil || *token == "" {
		return false
	}
	rec, found, err := bots.BotByID(ctx, from)
	return err == nil && found && !rec.Deleted && agentrelay.CtEq(*token, rec.HookToken)
}

func verifiedBotID(ctx context.Context, s *db.CoreStore, in Proof) (*string, error) {
	if in.BotIDHeader == nil {
		return nil, nil
	}
	id := strings.TrimSpace(*in.BotIDHeader)
	if id == "" {
		return nil, badProof()
	}
	if !SenderVerified(ctx, dbBots{s}, trimmedPtrOrNil(in.TokenHeader), id) {
		slog.Warn("refused a request that claimed a bot identity it could not prove", "claimed_bot", id)
		return nil, badProof()
	}
	return &id, nil
}

func VerifiedBotID(ctx context.Context, s *db.CoreStore, in Proof) (*string, error) {
	return verifiedBotID(ctx, s, in)
}

func badProof() error {
	return forbidden("bot_proof_mismatch", "帶了 X-AM-Bot-Id 就要附上那顆 bot 自己的 X-AM-Bot-Token；對不上不會退回使用者權限")
}

func ActorRole(ctx context.Context, s *db.CoreStore, in Proof) (*store.Role, error) {
	id, err := verifiedBotID(ctx, s, in)
	if err != nil || id == nil {
		return nil, err
	}
	return roleOfBot(ctx, s, *id)
}

func roleOfBot(ctx context.Context, s *db.CoreStore, id string) (*store.Role, error) {
	r, err := store.RoleOfBot(ctx, s, id)
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Cause: err}
	}
	return r, nil
}

func DeclaredPlainBot(ctx context.Context, s *db.CoreStore, in Proof) (*string, error) {
	id, err := verifiedBotID(ctx, s, in)
	if err != nil || id == nil {
		return nil, err
	}
	r, err := roleOfBot(ctx, s, *id)
	if err != nil {
		return nil, err
	}
	if r != nil {
		return nil, nil
	}
	return id, nil
}

func ForbidPlainBot(ctx context.Context, s *db.CoreStore, in Proof) error {
	id, err := DeclaredPlainBot(ctx, s, in)
	if err != nil || id == nil {
		return err
	}
	return PlainBotForbidden(*id, "這支只給 AGM 角色（巡檢／協調者）或沒有 bot 身份的使用者：這顆 bot 證明得了自己，但它不是巡檢也不是協調者")
}

func PlainBotForbidden(botID, message string) error {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{
		"error":   "forbidden",
		"reason":  "role_required",
		"message": message,
		"bot_id":  botID,
	}}
}

func RequireRole(ctx context.Context, s *db.CoreStore, in Proof) (store.Role, error) {
	r, err := ActorRole(ctx, s, in)
	if err != nil {
		return 0, err
	}
	if r == nil {
		return 0, forbidden("role_required", "這支只給 AGM 角色：要帶 X-AM-Bot-Id 與那顆 bot 自己的 X-AM-Bot-Token，而且那顆要是巡檢或協調者")
	}
	return *r, nil
}

func Intercept(ctx context.Context, s *db.CoreStore, emit Emit, in Incoming) (map[string]any, error) {
	if in.FromBotID == DaemonSender {
		return nil, nil
	}
	configured, err := store.ResponderConfigured(ctx, s)
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Cause: err}
	}
	if !configured {
		return nil, nil
	}
	target, err := roleOfBot(ctx, s, in.TargetBotID)
	if err != nil || target == nil {
		return nil, err
	}
	sender, err := roleOfBot(ctx, s, in.FromBotID)
	if err != nil {
		return nil, err
	}
	to, ok := Recipient(*target, sender)
	if !ok {
		return nil, nil
	}
	return Queue(ctx, s, emit, to, in)
}

func Queue(ctx context.Context, s *db.CoreStore, emit Emit, to store.Role, in Incoming) (map[string]any, error) {
	toBot, err := store.BotForRole(ctx, s, to)
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Cause: err}
	}
	sender, err := roleOfBot(ctx, s, in.FromBotID)
	if err != nil {
		return nil, err
	}
	quiet, matched, err := quietReason(ctx, s, in.FromBotID, sender, toBot, in.Mark)
	if err != nil {
		return nil, err
	}
	var fromBot *store.BotRecord
	if err := s.Read(func(q db.CoreConn) error {
		b, ok, err := store.LookupBot(ctx, q, in.FromBotID)
		if err != nil || !ok {
			return err
		}
		fromBot = &b
		return nil
	}); err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Cause: err}
	}
	fp, err := Fingerprint(to, in.TargetBotID, in.Text, in.Attachments)
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Cause: err}
	}
	nowUnix := time.Now().Unix()
	anchor := nowUnix
	if trimmedPtr(in.ClientRequestID) == "" {
		anchor = windowAnchor(ctx, s, in.FromBotID, fp, nowUnix)
	}
	key := EventKey(in.FromBotID, in.ClientRequestID, fp, anchor)
	payload := map[string]any{
		"to_role":           to.AsStr(),
		"wake":              quiet == nil,
		"quiet_reason":      strOrNil(quiet),
		"ack":               in.Mark.Ack,
		"reply_to":          strOrNil(trimmedPtrOrNil(in.Mark.ReplyTo)),
		"reply_to_matched":  boolOrNil(matched),
		"from_bot_id":       in.FromBotID,
		"from_name":         nameOrNil(fromBot),
		"from_role":         roleStrOrNil(sender),
		"target_bot_id":     in.TargetBotID,
		"text":              in.Text,
		"client_request_id": strOrNil(in.ClientRequestID),
		"attachments":       nonNilStrings(in.Attachments),
		"fingerprint":       fp,
		"sender_verified":   in.Verified,
		"via":               in.Via,
	}
	id, duplicate, err := insertOrFindRequest(ctx, s, to, in, fp, key, payload)
	if err != nil {
		return nil, err
	}
	var state string
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		state, err = store.InboxState(ctx, q, id)
		return err
	}); err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Cause: err}
	}
	if !duplicate && emit != nil {
		emit("supervisor_changed", map[string]any{"bot_request": id, "to_role": to.AsStr()})
	}
	slog.Info("bot request queued for AGM", "from", in.FromBotID, "to", to.AsStr(), "duplicate", duplicate, "quiet", quiet != nil, "via", in.Via)
	return map[string]any{
		"routed":         to.AsStr(),
		"queued":         true,
		"duplicate":      duplicate,
		"wake":           quiet == nil,
		"inbox_event_id": id,
		"state":          state,
		"fingerprint":    fp,
		"delivery":       "queued",
		"turn_id":        nil,
		"message_id":     nil,
		"note":           "已排入 AGM 協調佇列；有 pending 的申請就等裁示或用 inbox 查狀態，不要重複催問",
	}, nil
}

func insertOrFindRequest(ctx context.Context, s *db.CoreStore, to store.Role, in Incoming, fp, key string, payload map[string]any) (string, bool, error) {
	round := 1
	for {
		id, inserted, err := supervisorinbox.PushInbox(ctx, s, key, "bot_request", nil, &in.FromBotID, nil, payload)
		if err != nil {
			return "", false, &ports.LcError{Kind: ports.LcUpstream, Cause: err}
		}
		if inserted {
			rt := health.RouteEvent("bot_request", payload, nil)
			if err := s.Write(ctx, func(q db.CoreConn) error {
				return store.SetInboxRoleWake(ctx, q, id, rt.Role.AsStr(), rt.Wake)
			}); err != nil {
				return "", false, &ports.LcError{Kind: ports.LcUpstream, Cause: err}
			}
			return id, false, nil
		}
		var existing store.InboxEventByKey
		if err := s.Read(func(q db.CoreConn) error {
			var err error
			existing, err = store.InboxEventByEventKey(ctx, q, store.SupervisorID, key)
			return err
		}); err != nil {
			return "", false, &ports.LcError{Kind: ports.LcUpstream, Cause: err}
		}
		var old map[string]any
		if err := json.Unmarshal([]byte(existing.PayloadJSON), &old); err != nil || old == nil {
			old = map[string]any{}
		}
		if old["fingerprint"] != any(fp) {
			return "", false, &ports.LcError{Kind: ports.LcConflict, Message: "client_request_id already used for a different request", Body: map[string]any{
				"reason":               "request_mismatch",
				"inbox_event_id":       existing.ID,
				"client_request_id":    strOrNil(in.ClientRequestID),
				"existing_fingerprint": old["fingerprint"],
				"fingerprint":          fp,
			}}
		}
		noCrid := trimmedPtr(in.ClientRequestID) == ""
		if noCrid && existing.State == "handled" && round < 50 {
			round++
			base, _, _ := strings.Cut(key, "#")
			key = fmt.Sprintf("%s#%d", base, round)
			continue
		}
		if err := store.CountRoleDuplicate(ctx, s, to); err != nil {
			slog.Warn("could not count a duplicate bot request", "error", err)
		}
		return existing.ID, true, nil
	}
}

func RoleBotByID(ctx context.Context, s *db.CoreStore, botID string) (*string, error) {
	for _, role := range []store.Role{store.RolePatrol, store.RoleResponder} {
		bot, err := store.BotForRole(ctx, s, role)
		if err != nil {
			return nil, &ports.LcError{Kind: ports.LcUpstream, Cause: err}
		}
		if bot != nil && *bot == botID {
			return &botID, nil
		}
	}
	return nil, nil
}

func trimmedPtr(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

func trimmedPtrOrNil(p *string) *string {
	t := trimmedPtr(p)
	if t == "" {
		return nil
	}
	return &t
}

func strOrNil(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func boolOrNil(p *bool) any {
	if p == nil {
		return nil
	}
	return *p
}

func nameOrNil(b *store.BotRecord) any {
	if b == nil {
		return nil
	}
	return b.Name
}

func roleStrOrNil(r *store.Role) any {
	if r == nil {
		return nil
	}
	return r.AsStr()
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}
