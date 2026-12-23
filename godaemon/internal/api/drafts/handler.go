package drafts

import (
	"database/sql"
	"log/slog"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type updated struct {
	Key       string `json:"key"`
	Text      string `json:"text"`
	Rev       int64  `json:"rev"`
	ClientID  string `json:"client_id"`
	UpdatedAt string `json:"updated_at"`
}

type putIn struct {
	_        struct{} `serde:"PutIn"`
	Text     string   `json:"text"`
	ClientID string   `json:"client_id" serde:"default"`
}

func put(w http.ResponseWriter, r *http.Request) {
	if !deps.CanEmit() {
		deps.NotWired(w, r)
		return
	}
	var b putIn
	if !axumbody.Path(w, r, "key") || !axumbody.Read(w, r, &b) {
		return
	}
	key, text, clientID := r.PathValue("key"), b.Text, b.ClientID
	if e := validate(key, text, clientID); e != nil {
		e.Write(w)
		return
	}
	rw, err := db.SharedRW(deps.Current().DataDir)
	if err != nil {
		slog.Warn("drafts 寫入池開不起來", "error", err)
		deps.Fail(w, r, err)
		return
	}
	ctx := r.Context()
	var out *draft
	var changed bool
	if err := db.WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		var err error
		out, changed, err = putInTx(ctx, tx, key, text, db.Now())
		return err
	}); err != nil {
		apierr.FromWrite(err).Write(w)
		return
	}
	if out == nil {
		if text != "" {
			apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "draft_target_gone", "key": key})
			return
		}
		apierr.JSON(w, http.StatusOK, map[string]any{"key": key, "rev": 0, "updated_at": nil})
		return
	}
	if changed {
		deps.EmitAfterCommit("draft_updated", updated{out.Key, out.Text, out.Rev, clientID, out.UpdatedAt})()
	}
	apierr.JSON(w, http.StatusOK, map[string]any{"key": out.Key, "rev": out.Rev, "updated_at": out.UpdatedAt})
}

func validate(key, text, clientID string) *apierr.Error {
	bad := func(body map[string]any) *apierr.Error {
		return &apierr.Error{Status: http.StatusBadRequest, Body: body}
	}
	switch {
	case !validKey(key):
		return bad(map[string]any{"error": "bad_draft_key", "message": "key must be bot:<id>, group:<id> or shell:<host>/<pane>"})
	case len(text) > maxTextBytes:
		return bad(map[string]any{"error": "draft_too_large", "max_bytes": maxTextBytes})
	case len(clientID) > maxClientIDBytes:
		return bad(map[string]any{"error": "bad_request", "message": "client_id too long"})
	}
	return nil
}

func init() {
	deps.Route("/api/drafts", deps.UserOnly, http.HandlerFunc(list))
	deps.RouteWrite(http.MethodPut, "/api/drafts/{key}", "drafts", deps.UserAndProxiedBot, http.HandlerFunc(put))
}
