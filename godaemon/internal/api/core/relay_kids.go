package core

import (
	"log/slog"
	"mime"
	"net/http"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kidscache"
)

func init() {
	deps.RouteWrite(http.MethodPost, "/relay/kids", Group, deps.SelfAuthenticated, ready(relayKids))
}

func relayKidsBotID(r *http.Request) (string, bool) {
	if ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || ct != "application/x-www-form-urlencoded" {
		return "", false
	}
	if err := r.ParseForm(); err != nil {
		return "", false
	}
	v, ok := r.PostForm["bot_id"]
	if !ok {
		return "", false
	}
	return v[0], true
}

func writeText(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text))
}

func relayKids(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	if rt.Statuslines == nil {
		deps.Proxy(w, r)
		return
	}
	botID, ok := relayKidsBotID(r)
	if !ok {
		deps.Proxy(w, r)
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
	if err != nil || b == nil || b.DeletedAt != nil || token == "" || !agentrelay.CtEq(token, b.HookToken) {
		writeText(w, http.StatusUnauthorized, "")
		return
	}
	if cagedErr != nil || caged {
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
