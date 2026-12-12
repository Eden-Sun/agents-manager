package relay

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
)

const sqlRelayTarget = `SELECT r.id FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id
         WHERE r.state='running' AND b.deleted_at IS NULL AND p.handed_off_to IS NULL AND p.host=?
           AND COALESCE(r.herdr_session,?)=? AND (b.id=? OR r.pane_id=?) LIMIT 2`

const (
	msgRoutingUnavailable = "這則可能是寫給 AGM 的，但現在排不進協調佇列：沒有送出，也不會直接打進它的 pane，請稍後重試"
	msgTargetUnreadable   = "收件目標狀態暫時讀不到；沒有直送，請稍後重試"
	msgSenderHostUnread   = "寄件者所在主機暫時讀不到；沒有直送，請稍後重試"
	msgTargetUnverified   = "無法確認目標 bot，請使用 bot ID"
)

type AnnounceWatch interface {
	Resolve(ctx context.Context, fromBot, toRunID string) (*db.Run, error)
	NoteHandoffDirect(ctx context.Context, fromBot, toRunID string)
	SenderTurnAt(ctx context.Context, botID, at string) (string, bool, error)
	OnResolvedAnnounce(ctx context.Context, fromBot, fromTurn, text string, run *db.Run)
}

type HostSessions interface {
	SessionForHost(ctx context.Context, host string) (string, bool)
}

type RelayAnnounce struct {
	BotID, ToAgent, Text                       string
	ToBotID, ToRunID, DeliveryID, Ack, ReplyTo *string
}

type RelayPane struct{ BotID, PaneID, Purpose string }

func (d *Deps) RouteProblem() string {
	return d.routeProblem(ports.ModeReplay)
}

func (d *Deps) LiveRouteProblem() string {
	if why := d.ChildAuthProblem(); why != "" {
		return why
	}
	return d.routeProblem(ports.ModeLive)
}

func (d *Deps) routeProblem(mode ports.Mode) string {
	if d == nil || d.Store == nil || d.Locks == nil || d.Gate == nil || d.Policy == nil || d.Roles == nil ||
		d.Hosts == nil || d.Support == nil || d.Watch == nil || d.Sessions == nil || d.Relays == nil {
		return "relay 路由的依賴沒接齊"
	}
<<<<<<< HEAD
	if d.Mode != ports.ModeReplay && d.Mode != ports.ModeLive {
		return "relay 路由不認得執行模式 " + strconv.Quote(string(d.Mode))
=======
	if d.Mode != mode {
		if mode == ports.ModeLive {
			return "relay 路由需要正式模式"
		}
		return "relay 路由在 go-p3 只接影子（replay）模式，Mode 是 " + string(d.Mode)
>>>>>>> origin/go/s1-live-child-routes
	}
	for _, f := range []struct {
		name string
		v    any
	}{{"Hosts", d.Hosts}, {"Support", d.Support}, {"Watch", d.Watch}, {"Sessions", d.Sessions}, {"Herdr", d.Herdr}} {
		if f.v == nil {
			continue
		}
<<<<<<< HEAD
		if m, ok := f.v.(ports.ModeMarker); !ok || m.PortMode() != d.Mode {
			return f.name + " 的 PortMode 與 relay 的執行模式 " + string(d.Mode) + " 不一致"
=======
		if m, ok := f.v.(ports.ModeMarker); !ok || m.PortMode() != mode {
			if mode == ports.ModeLive {
				return f.name + " 沒有標 live 的 PortMode"
			}
			return f.name + " 沒有標 replay 的 PortMode（會碰真 pane、真 herdr 或正式家目錄）"
>>>>>>> origin/go/s1-live-child-routes
		}
	}
	return ""
}

func (d *Deps) hookBot(ctx context.Context, botID, token string) *spawnBot {
	b, err := d.loadSpawnBot(ctx, botID)
	if err != nil || b == nil || b.DeletedAt != nil || token == "" || !agentrelay.CtEq(token, b.HookToken) {
		return nil
	}
	return b
}

func (d *Deps) relayTargetRun(ctx context.Context, sender, target string) (*db.Run, error) {
	host, err := d.botHost(ctx, sender)
	if err != nil {
		return nil, err
	}
	fallback, ok := d.Sessions.SessionForHost(ctx, host)
	if !ok {
		return nil, nil
	}
	senderRun, err := d.activeRun(ctx, sender)
	if err != nil {
		return nil, err
	}
	session := fallback
	if senderRun != nil && senderRun.HerdrSession != nil {
		session = *senderRun.HerdrSession
	}
	var botID, paneID any
	if id, isBot := strings.CutPrefix(target, "bot:"); isBot {
		botID = id
	} else {
		paneID = target
	}
	var run *db.Run
	err = d.read(func(q db.CoreConn) error {
		ids, err := strings1(ctx, q, sqlRelayTarget, host, fallback, session, botID, paneID)
		if err != nil || len(ids) != 1 {
			return err
		}
		run, err = db.Fetch[db.Run](ctx, q, ids[0])
		return err
	})
	return run, err
}

func announceUnavailable(detail, message string) SpawnResult {
	return SpawnResult{Status: http.StatusServiceUnavailable, Body: map[string]any{
		"error": "relay_watch_unavailable", "watch_unavailable": true, "retryable": true, "detail": detail, "message": message}}
}

func routingUnavailable(to, why string) SpawnResult {
	slog.Warn("could not route a bot request for AGM; refusing instead of falling back to the pane", "to", to, "error", why)
	return SpawnResult{Status: http.StatusServiceUnavailable, Body: map[string]any{
		"error": "routing_unavailable", "routing_unavailable": true, "retryable": true, "detail": why, "message": msgRoutingUnavailable}}
}

func (d *Deps) emitFn() responder.Emit {
	if d.Emit == nil {
		return func(string, map[string]any) {}
	}
	return d.Emit
}

func filled(p *string) bool { return p != nil && *p != "" }

func (d *Deps) RelayAnnounce(ctx context.Context, h http.Header, body RelayAnnounce) SpawnResult {
	if d.hookBot(ctx, body.BotID, h.Get("X-AM-Bot-Token")) == nil {
		return SpawnResult{Status: http.StatusUnauthorized, Body: map[string]any{"error": "unknown bot or bad token"}}
	}
	if d.refusesBotPrincipal(ctx, body.BotID) {
		return SpawnResult{Status: http.StatusForbidden, Body: map[string]any{"error": "forbidden", "reason": "restricted_bot"}}
	}
	if !filled(body.ToBotID) && (strings.HasPrefix(body.ToAgent, "bot:") || strings.Contains(body.ToAgent, ":p")) {
		run, err := d.relayTargetRun(ctx, body.BotID, body.ToAgent)
		if err != nil {
			return SpawnResult{Status: http.StatusServiceUnavailable, Body: map[string]any{"error": "relay_watch_unavailable", "retryable": true, "detail": err.Error()}}
		}
		body.ToBotID = nil
		if id, isBot := strings.CutPrefix(body.ToAgent, "bot:"); isBot {
			body.ToBotID = &id
		} else if run != nil {
			id := run.BotID
			body.ToBotID = &id
		}
		body.ToRunID = nil
		if run != nil {
			id := run.ID
			body.ToRunID = &id
		}
	}
	target, err := d.relayTargetRun(ctx, body.BotID, body.ToAgent)
	if err != nil {
		return SpawnResult{Status: http.StatusServiceUnavailable, Body: map[string]any{"error": "relay_watch_unavailable", "watch_unavailable": true, "retryable": true}}
	}
	if target == nil {
		return SpawnResult{Status: http.StatusForbidden, Body: map[string]any{"error": "relay_target_unverified", "message": msgTargetUnverified}}
	}
	if filled(body.ToBotID) && *body.ToBotID != target.BotID {
		return SpawnResult{Status: http.StatusBadRequest, Body: map[string]any{"error": "relay_recipient_mismatch"}}
	}
	if err := d.allowed(ctx, body.BotID, target.BotID, AdmitNewRequest); err != nil {
		kind, reason := classify(err)
		switch kind {
		case DenyMemberDisabled:
			return SpawnResult{Status: http.StatusForbidden, Body: map[string]any{"error": "forbidden", "reason": "member_disabled", "message": reason}}
		case DenyDenied:
			return SpawnResult{Status: http.StatusForbidden, Body: map[string]any{"error": "forbidden", "reason": reason}}
		case DenyUnavailable:
		}
		return SpawnResult{Status: http.StatusServiceUnavailable, Body: map[string]any{"error": "authorization_unavailable", "reason": reason}}
	}
	toBot, toRun := target.BotID, target.ID
	if toBot == "" || !filled(body.DeliveryID) {
		return ok(map[string]any{})
	}
	role, err := responder.RoleBotByID(ctx, d.Store, toBot)
	if err != nil {
		return routingUnavailable(body.ToAgent, fmt.Sprint(err))
	}
	if role != nil {
		ack := body.Ack != nil && (strings.TrimSpace(*body.Ack) == "1" || strings.TrimSpace(*body.Ack) == "true")
		v, err := responder.Intercept(ctx, d.Store, d.emitFn(), responder.Incoming{
			TargetBotID: *role, FromBotID: body.BotID, Text: body.Text, Verified: true, Via: "herdr_shim",
			Mark: responder.ReplyMark{Ack: ack, ReplyTo: body.ReplyTo}})
		if err != nil {
			return routingUnavailable(body.ToAgent, fmt.Sprint(err))
		}
		if v != nil {
			return ok(v)
		}
	}
	var relayRun *db.Run
	if strings.TrimSpace(body.Text) != "" {
		run, err := d.Watch.Resolve(ctx, body.BotID, toRun)
		if err != nil {
			slog.Warn("relay watch admission failed; refusing direct prompt so the shim can retry", "to", body.ToAgent, "error", err)
			return announceUnavailable(err.Error(), msgTargetUnreadable)
		}
		if run == nil {
			d.Watch.NoteHandoffDirect(ctx, body.BotID, toRun)
		}
		relayRun = run
	}
	if relayRun != nil && relayRun.BotID != toBot {
		return SpawnResult{Status: http.StatusBadRequest, Body: map[string]any{"error": "relay_recipient_mismatch"}}
	}
	host, err := d.botHost(ctx, body.BotID)
	if err != nil {
		slog.Warn("relay announce could not read the sender's host; refusing direct prompt so the shim can retry", "to", body.ToAgent, "error", err)
		return announceUnavailable(err.Error(), msgSenderHostUnread)
	}
	fromTurn, found, err := d.Watch.SenderTurnAt(ctx, body.BotID, db.Now())
	if err != nil {
		slog.Warn("relay announce could not find the sender's running turn", "bot", body.BotID, "error", err)
		found = false
	}
	var turnPtr *string
	if found {
		turnPtr = &fromTurn
	} else {
		fromTurn = ""
	}
	if relayRun == nil || !nonEmpty(relayRun.PaneID) {
		return ok(map[string]any{})
	}
	pane := *relayRun.PaneID
	if d.Relays.AnnounceDelivery(ports.HostID(host), ports.BotID(body.BotID), ports.RunID(relayRun.ID), *body.DeliveryID, body.Text, turnPtr) {
		d.Watch.OnResolvedAnnounce(ctx, body.BotID, fromTurn, body.Text, relayRun)
	}
	return ok(map[string]any{"to_pane_id": pane})
}

func (d *Deps) RelayPane(ctx context.Context, h http.Header, body RelayPane) SpawnResult {
	bot := d.hookBot(ctx, body.BotID, h.Get("X-AM-Bot-Token"))
	if bot == nil {
		return SpawnResult{Status: http.StatusUnauthorized, Body: map[string]any{"error": "unknown bot or bad token"}}
	}
	if d.refusesBotPrincipal(ctx, bot.ID) {
		return SpawnResult{Status: http.StatusForbidden, Body: map[string]any{"error": "forbidden", "reason": "restricted_bot"}}
	}
	host, err := d.botHost(ctx, bot.ID)
	if err != nil {
		return SpawnResult{Status: http.StatusServiceUnavailable, Body: map[string]any{"error": "bot host unreadable; retry"}}
	}
	if err := d.Support.NotePurpose(ctx, host, body.PaneID, bot.ID, strings.TrimSpace(body.Purpose)); err != nil {
		slog.Warn("could not record a pane purpose", "pane", body.PaneID, "error", err)
		return ok(map[string]any{"pane_id": body.PaneID, "recorded": false})
	}
	d.Support.RequestImmediatePass(host)
	return ok(map[string]any{"pane_id": body.PaneID, "purpose": body.Purpose})
}
