package share

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

const group = "share"

type BotLocker interface {
	LockBot(ctx context.Context, bot ports.BotID) (ports.BotLockGuard, error)
}

type Runtime struct {
	Store *db.CoreStore
	Admin admin.AdminDeps
	Locks BotLocker
	Kick  func(botID string)
	Emit  func(kind string, payload map[string]any)
}

func (rt *Runtime) ready() bool {
	return rt != nil && rt.Store != nil && rt.Admin.Store != nil && rt.Admin.Cfg != nil && rt.Locks != nil && rt.Kick != nil && rt.Emit != nil
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) { current.Store(&rt) }

func Reset() { current.Store(nil) }

func init() {
	deps.RouteGroup("/api/bots/{id}/share", group, deps.UserOnly, serve(getShare))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/share", group, deps.UserOnly, serve(postShare))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/share/rotate", group, deps.UserOnly, serve(postRotate))
}

type handler func(rt *Runtime, r *http.Request, id string) (map[string]any, error)

func serve(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if !rt.ready() {
			deps.Proxy(w, r)
			return
		}
		out, err := h(rt, r, r.PathValue("id"))
		var rejected *bodyRejection
		switch {
		case errors.Is(err, axumjson.ErrBodyUnread):
			axumbody.Unreadable(w, r)
		case errors.As(err, &rejected):
			writeRejection(w, rejected)
		case err != nil:
			writeErr(w, err)
		default:
			write(w, http.StatusOK, out)
		}
	})
}

func (rt *Runtime) lock(ctx context.Context, id string) (func(), error) {
	guard, err := rt.Locks.LockBot(ctx, ports.BotID(id))
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	return guard.Unlock, nil
}

func (rt *Runtime) changed(id string, enabled, allowEmbed bool) {
	rt.Emit(eventbus.KindBotShareChanged, map[string]any{"bot_id": id, "enabled": enabled, "allow_embed": allowEmbed})
}

func getShare(rt *Runtime, r *http.Request, id string) (map[string]any, error) {
	ctx := r.Context()
	unlock, err := rt.lock(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	ok, err := admin.ShareableBot(ctx, rt.Admin, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return map[string]any{
			"shareable": false, "enabled": false, "url": nil, "needs_rotate": false, "token_hint": nil,
			"created_at": nil, "last_used_at": nil, "allow_embed": false,
		}, nil
	}
	return admin.State(ctx, rt.Admin, id)
}

type shareIn struct {
	_          struct{} `serde:"ShareIn"`
	Enabled    bool     `json:"enabled"`
	AllowEmbed *bool    `json:"allow_embed" serde:"default"`
}

type bodyRejection axumjson.Rejection

func (b *bodyRejection) Error() string { return b.Message }

func decodeShareIn(r *http.Request) (shareIn, error) {
	var in shareIn
	rej, err := axumjson.Read(r, &in)
	if err != nil {
		return shareIn{}, axumjson.ErrBodyUnread
	}
	if rej.Status != 0 {
		return shareIn{}, (*bodyRejection)(&rej)
	}
	return in, nil
}

const maxRejectionBytes = 64 << 10

func writeRejection(w http.ResponseWriter, rej *bodyRejection) {
	if rej.Status == http.StatusRequestEntityTooLarge {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(rej.Status)
		_, _ = w.Write([]byte(rej.Message))
		return
	}
	message := rej.Message
	if len(message) > maxRejectionBytes {
		message = ""
	}
	write(w, rej.Status, map[string]any{"error": "bad_request", "message": message})
}

func (rt *Runtime) requireShareable(ctx context.Context, id string) error {
	ok, err := admin.ShareableBot(ctx, rt.Admin, id)
	if err != nil {
		return err
	}
	if !ok {
		return admin.NotShareable(id)
	}
	return nil
}

func postShare(rt *Runtime, r *http.Request, id string) (map[string]any, error) {
	in, err := decodeShareIn(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	unlock, err := rt.lock(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := rt.requireShareable(ctx, id); err != nil {
		return nil, err
	}
	if in.AllowEmbed != nil {
		trusted, err := sharecore.IsTrusted(ctx, rt.Store, id)
		if err != nil {
			return nil, admin.StoreErr(err)
		}
		if !trusted {
			return nil, &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{
				"error": "bad_request", "reason": "share_embed_trusted_only", "message": "「允許 iframe 嵌入」只給信任分享的 bot",
			}}
		}
	}
	if !in.Enabled {
		changed, err := sharecore.DisableShare(ctx, rt.Store, id)
		if err != nil {
			return nil, admin.StoreErr(err)
		}
		if changed {
			rt.Kick(id)
			rt.changed(id, false, false)
		}
		return admin.State(ctx, rt.Admin, id)
	}
	if _, err := admin.BaseURL(ctx, rt.Admin); err != nil {
		return nil, err
	}
	out, err := sharecore.SetShareEnabled(ctx, rt.Store, id, in.AllowEmbed)
	if err != nil {
		return nil, admin.StoreErr(err)
	}
	if out.Changed {
		rt.changed(id, true, out.AllowEmbed)
	}
	return admin.State(ctx, rt.Admin, id)
}

func postRotate(rt *Runtime, r *http.Request, id string) (map[string]any, error) {
	ctx := r.Context()
	unlock, err := rt.lock(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := rt.requireShareable(ctx, id); err != nil {
		return nil, err
	}
	if _, err := admin.BaseURL(ctx, rt.Admin); err != nil {
		return nil, err
	}
	token, err := sharecore.RotateShare(ctx, rt.Store, id)
	if err != nil {
		return nil, admin.StoreErr(err)
	}
	if token == nil {
		return nil, ports.NewLcConflict("share_disabled", map[string]any{"bot_id": id, "message": "分享沒開著，先開分享"})
	}
	rt.Kick(id)
	state, err := admin.State(ctx, rt.Admin, id)
	if err != nil {
		return nil, err
	}
	allowEmbed, _ := state["allow_embed"].(bool)
	rt.changed(id, true, allowEmbed)
	return state, nil
}

func write(w http.ResponseWriter, status int, body map[string]any) {
	raw, err := serdejson.MarshalSorted(body)
	if err != nil {
		slog.Warn("share response was not serialized", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeErr(w http.ResponseWriter, err error) {
	var lc *ports.LcError
	switch {
	case !errors.As(err, &lc):
		write(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": err.Error()})
	case lc.Body != nil:
		write(w, lc.HTTPStatus(), lc.Body)
	case lc.Kind == ports.LcNotFound:
		write(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": lc.Message})
	default:
		write(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": lc.Error()})
	}
}
