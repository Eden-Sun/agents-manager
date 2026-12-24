package core

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kidscache"
)

func init() {
	deps.RouteWrite(http.MethodPost, "/relay/kids", Group, deps.SelfAuthenticated, ready(relayKids))
}

func relayKids(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	if rt.Statuslines == nil {
		deps.Proxy(w, r)
		return
	}
	var botID string
	if !decodeForm(w, r, axumjson.Need("bot_id", &botID)) {
		return
	}
	token := r.Header.Get("X-AM-Bot-Token")
	ctx := r.Context()
	var b *db.Bot
	var caged bool
	var cagedErr error
	err := rt.Store.Read(func(q db.CoreConn) (err error) {
		if b, err = db.Fetch[db.Bot](ctx, q, botID); err != nil || b == nil {
			return err
		}
		caged, cagedErr = db.IsCaged(ctx, q, botID)
		return nil
	})
	if err != nil {
		slog.Warn("could not read the bot for its child cache", "bot", botID, "error", err)
		writeText(w, http.StatusServiceUnavailable, "")
		return
	}
	if b == nil || b.DeletedAt != nil || token == "" || !agentrelay.CtEq(token, b.HookToken) {
		writeText(w, http.StatusUnauthorized, "")
		return
	}
	if cagedErr != nil {
		slog.Warn("could not read the bot restriction for its child cache", "bot", botID, "error", cagedErr)
		writeText(w, http.StatusServiceUnavailable, "")
		return
	}
	if caged {
		writeText(w, http.StatusForbidden, "")
		return
	}
	var text string
	err = rt.Store.Read(func(q db.CoreConn) (err error) {
		text, err = kidscache.TextFor(ctx, q, rt.Statuslines, botID, time.Now().UTC())
		return err
	})
	if err != nil {
		slog.Warn("could not list child cache state", "bot", botID, "error", err)
		writeText(w, http.StatusServiceUnavailable, "")
		return
	}
	writeText(w, http.StatusOK, text)
}
