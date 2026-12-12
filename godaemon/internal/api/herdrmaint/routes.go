package herdrmaint

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrmaint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
)

const (
	group       = "herdr-maintenance"
	service     = "herdr-upgrade"
	alreadyOpen = "herdr maintenance is already open"
	resumeTask  = "herdr-upgrade-resume"
	wakeWhy     = "使用者按了啟動"

	maxNotifyBytes = 4096

	resumeOutcomeSQL = "SELECT resume_session_id, resume_outcome, native_session_id FROM runs WHERE id = ?"
)

var ErrNotWired = errors.New("herdr maintenance routes: dependency not wired")

type Runtime struct {
	Store   *db.CoreStore
	Windows *herdrmaint.Service

	WindowGaps func() []string
	NotifyGaps func() []string
	ResumeGaps func() []string

	Notify func(ctx context.Context, bot, text, crid string) (ports.PromptOut, error)
	Wake   func(ctx context.Context, bot, why string) (bool, error)
	Start  func(ctx context.Context, bot string, opts ports.StartOpts) (string, error)
	Spawn  func(name string, fn func(context.Context))
}

var current atomic.Pointer[Runtime]

func Configure(rt *Runtime) error {
	if rt == nil || rt.Store == nil || rt.Windows == nil || rt.WindowGaps == nil || rt.NotifyGaps == nil || rt.ResumeGaps == nil ||
		rt.Notify == nil || rt.Wake == nil || rt.Start == nil || rt.Spawn == nil {
		return ErrNotWired
	}
	current.Store(rt)
	return nil
}

func Reset() { current.Store(nil) }

func init() {
	windows := func(rt *Runtime) []string { return rt.WindowGaps() }
	deps.RouteGroup("/api/supervisor/herdr-maintenance", group, deps.UserAndBot, serve(windows, getWindow))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/herdr-maintenance/open", group, deps.UserAndBot, serve(windows, postOpen))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/herdr-maintenance/end", group, deps.UserAndBot, serve(windows, postEnd))
	deps.RouteWrite(http.MethodPost, "/api/services/herdr-upgrade/notify", group, deps.UserBotAndService,
		serve(func(rt *Runtime) []string { return rt.NotifyGaps() }, postNotify))
	deps.RouteWrite(http.MethodPost, "/api/services/herdr-upgrade/resume/{id}", group, deps.UserBotAndService,
		serve(func(rt *Runtime) []string { return rt.ResumeGaps() }, postResume))
}

func windowJSON(w *herdrmaint.Window) any {
	if w == nil {
		return nil
	}
	return w.JSON()
}

func actorRole(ctx context.Context, rt *Runtime, r *http.Request) (string, error) {
	role, err := responder.ActorRole(ctx, rt.Store, proofOf(r))
	if err != nil {
		return "", err
	}
	if role == nil {
		return "", forbidden(map[string]any{
			"error": "forbidden", "reason": "herdr_maintenance_forbidden",
			"message": "只有 AGM 角色可以開關 herdr 維護狀態",
		})
	}
	return role.AsStr(), nil
}

func getWindow(ctx context.Context, rt *Runtime, _ *http.Request) (any, error) {
	w, err := rt.Windows.Active(ctx)
	if err != nil {
		return nil, up(err)
	}
	return map[string]any{"active": w != nil, "window": windowJSON(w), "max_minutes": herdrmaint.MaxMinutes}, nil
}

type openIn struct {
	Minutes *int64  `json:"minutes"`
	Reason  *string `json:"reason"`
}

func postOpen(ctx context.Context, rt *Runtime, r *http.Request) (any, error) {
	var b openIn
	if err := decodeOptional(r, &b); err != nil {
		return nil, err
	}
	role, err := actorRole(ctx, rt, r)
	if err != nil {
		return nil, err
	}
	minutes := herdrmaint.MaxMinutes
	if b.Minutes != nil {
		minutes = *b.Minutes
	}
	if minutes < 1 || minutes > herdrmaint.MaxMinutes {
		return nil, bad(fmt.Sprintf("minutes 要在 1..=%d", herdrmaint.MaxMinutes))
	}
	reason := ""
	if b.Reason != nil {
		reason = strings.TrimSpace(*b.Reason)
	}
	if reason == "" {
		return nil, bad("reason 必填（會寫進稽核紀錄）")
	}
	w, err := rt.Windows.Active(ctx)
	if err != nil {
		return nil, up(err)
	}
	if w != nil {
		return nil, ports.NewLcConflict(alreadyOpen, map[string]any{"window": w.JSON()})
	}
	opened, err := rt.Windows.OpenAs(ctx, minutes, role, reason)
	if err != nil {
		return nil, up(err)
	}
	if opened == nil {
		return nil, ports.NewLcConflict(alreadyOpen, nil)
	}
	return map[string]any{"active": true, "window": opened.JSON()}, nil
}

type closeIn struct {
	Reason *string `json:"reason"`
}

func postEnd(ctx context.Context, rt *Runtime, r *http.Request) (any, error) {
	var b closeIn
	if err := decodeOptional(r, &b); err != nil {
		return nil, err
	}
	role, err := actorRole(ctx, rt, r)
	if err != nil {
		return nil, err
	}
	w, err := rt.Windows.Active(ctx)
	if err != nil {
		return nil, up(err)
	}
	if w == nil {
		return map[string]any{"active": false, "closed": false}, nil
	}
	out, err := rt.Windows.Close(ctx, *w, role, b.Reason)
	if err != nil {
		return nil, up(err)
	}
	now, err := rt.Windows.Row(ctx)
	if err != nil {
		return nil, up(err)
	}
	switch {
	case out.Closed:
		return map[string]any{"active": now != nil, "closed": true, "retired_children": out.Retired}, nil
	case now != nil:
		return nil, ports.NewLcConflict("herdr_maintenance_superseded", map[string]any{
			"window": now.JSON(), "retired_children": out.Retired,
			"message": "這扇窗口已經被另一扇取代，沒有關掉新的那扇；要結束新窗口請再呼叫一次。",
		})
	}
	return map[string]any{"active": false, "closed": false, "retired_children": out.Retired}, nil
}

func requireService(ctx context.Context) error {
	if p, ok := auth.FromContext(ctx); ok && p.Kind == auth.Service && p.ServiceID == service {
		return nil
	}
	return forbidden(map[string]any{"error": "forbidden", "reason": "service_only", "service": service})
}

type notifyIn struct {
	Text string `json:"text"`
}

func postNotify(ctx context.Context, rt *Runtime, r *http.Request) (any, error) {
	var b notifyIn
	if err := decodeBody(r, &b, serdejson.UnmarshalOptions{DenyUnknownFields: true}); err != nil {
		return nil, err
	}
	if err := requireService(ctx); err != nil {
		return nil, err
	}
	text := strings.TrimSpace(b.Text)
	if text == "" || len(text) > maxNotifyBytes {
		return nil, bad("text must be 1..=4096 bytes")
	}
	bot, err := responder.ResponderBot(ctx, rt.Store)
	if err != nil {
		return nil, up(err)
	}
	if bot == nil {
		return nil, &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "responder_unavailable", "retry_after_secs": 30}}
	}
	return rt.Notify(ctx, bot.ID, text, "herdr-upgrade-notify-"+db.NewULID())
}
