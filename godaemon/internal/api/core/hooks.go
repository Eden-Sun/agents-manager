package core

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
)

const (
	hookBotSQL      = "SELECT kind, hook_token, deleted_at FROM bots WHERE id = ?"
	maxHookBodySize = 2 << 20
)

type HookInbox interface {
	Accept(ctx context.Context, body hookrecv.HookBody, source hookinbox.Source) (hookinbox.Accepted, error)
}

type HookSink interface {
	WakeInbox()
	OfferStatusline(body hookrecv.HookBody)
}

func init() {
	deps.RouteWrite(http.MethodPost, "/hook/{provider}", Group, deps.SelfAuthenticated, ready(receiveHook))
}

func readHookBot(ctx context.Context, s *db.CoreStore, id string) hookrecv.BotAuth {
	var b hookrecv.BotAuth
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, hookBotSQL, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var deleted sql.NullString
			if err := rows.Scan(&b.Kind, &b.Token, &deleted); err != nil {
				return err
			}
			b.Deleted = deleted.Valid
			b.Found = true
		}
		return rows.Err()
	})
	if err != nil {
		return hookrecv.BotAuth{}
	}
	return b
}

func decodeHook(r *http.Request) (hookrecv.HookBody, bool) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !(mt == "application/json" || (strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json"))) {
		return hookrecv.HookBody{}, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxHookBodySize+1))
	if err != nil || len(raw) > maxHookBodySize {
		return hookrecv.HookBody{}, false
	}
	b, err := hookrecv.DecodeHookBody(string(raw))
	return b, err == nil
}

func receiveHook(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	body, ok := decodeHook(r)
	if !ok {
		deps.Proxy(w, r)
		return
	}
	bot := readHookBot(r.Context(), rt.Store, body.BotID)
	provider := body.Provider
	if provider == "" {
		provider = r.PathValue("provider")
	}
	provider = asciiLower(provider)
	adm := hookrecv.AdmitHook(bot, r.Header.Get("X-AM-Bot-Token"), r.PathValue("provider"), body)
	switch adm.Route {
	case hookrecv.RouteReject:
		out := map[string]any{"error": adm.Error}
		if adm.Error == hookrecv.ErrProviderMismatch {
			slog.Warn("hook from another provider; ignored", "bot", body.BotID, "kind", bot.Kind, "provider", provider)
			out["bot_kind"], out["provider"] = bot.Kind, provider
		}
		apierr.JSON(w, adm.Status, out)
		return
	case hookrecv.RouteStatusLine:
		body.Provider = provider
		rt.Hooks.OfferStatusline(body)
		apierr.JSON(w, http.StatusOK, map[string]any{})
		return
	case hookrecv.RouteStore:
	}
	body.Provider = provider
	accepted, err := rt.Inbox.Accept(context.WithoutCancel(r.Context()), body, hookinbox.SourceHTTP)
	if status := hookrecv.PersistStatus(err); status != http.StatusOK {
		slog.Error("hook not persisted; telling the sender to spool it", "bot", body.BotID, "error", err)
		apierr.JSON(w, status, map[string]any{"error": "not persisted"})
		return
	}
	rt.Hooks.WakeInbox()
	apierr.JSON(w, http.StatusOK, map[string]any{"stored": accepted == hookinbox.Stored})
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
