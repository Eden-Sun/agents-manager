package c4

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

var store atomic.Pointer[sql.DB]

func Bind(d *sql.DB) {
	store.Store(d)
}

const expertNoChildMessage = "專家模式沒有 child：用 agm peers 找同專案的頂層執行者／顧問，以 herdr agent prompt bot:<id> --expect-result 派工；管理者缺人手用 agm hire 增聘執行者。"

func init() {
	routes.Register(http.MethodGet, "/api/bots/update-restart", auth.Require(auth.User)(http.HandlerFunc(updateRestart)))
	routes.Register(http.MethodGet, "/api/spawn-authority", auth.Require(auth.User, auth.Bot)(http.HandlerFunc(spawnAuthority)))
	routes.Register(http.MethodGet, "/api/bots/{id}/scratchpad", auth.Require(auth.User)(http.HandlerFunc(scratchpadGone)))
	routes.Register(http.MethodGet, "/api/bots/{id}/scratchpad/file", auth.Require(auth.User)(http.HandlerFunc(scratchpadGone)))
}

func updateRestart(w http.ResponseWriter, r *http.Request) {
	d, ok := bound(w)
	if !ok {
		return
	}
	ids, err := listRows(r.Context(), d,
		`SELECT u.bot_id FROM bot_update_restart u JOIN bots b ON b.id = u.bot_id WHERE b.deleted_at IS NULL ORDER BY u.requested_at, u.bot_id`,
		func(rows *sql.Rows) (string, error) {
			var id string
			err := rows.Scan(&id)
			return id, err
		})
	if err != nil {
		writeUpstream(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bot_ids": ids})
}

func spawnAuthority(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p.Kind != auth.Bot {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	d, ok := bound(w)
	if !ok {
		return
	}
	var (
		projectID, managedBy string
		parentBotID          sql.NullString
		botDeleted           sql.NullString
	)
	err := d.QueryRowContext(r.Context(),
		`SELECT project_id, managed_by, parent_bot_id, deleted_at FROM bots WHERE id = ?`, p.BotID).
		Scan(&projectID, &managedBy, &parentBotID, &botDeleted)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && botDeleted.Valid) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	if err != nil {
		writeUpstream(w, err)
		return
	}
	var mode string
	var projectDeleted sql.NullString
	err = d.QueryRowContext(r.Context(),
		`SELECT mode, deleted_at FROM projects WHERE id = ?`, projectID).
		Scan(&mode, &projectDeleted)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && projectDeleted.Valid) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	if err != nil {
		writeUpstream(w, err)
		return
	}
	if parentBotID.Valid || managedBy == "child" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "reason": "child_cannot_spawn"})
		return
	}
	if mode == "expert" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "reason": "expert_no_child", "message": expertNoChildMessage})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"allowed": true})
}

func scratchpadGone(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "what": "scratchpad"})
}

func bound(w http.ResponseWriter) (*sql.DB, bool) {
	d := store.Load()
	if d == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable", "message": "唯讀資料庫尚未綁定"})
		return nil, false
	}
	return d, true
}

func listRows[T any](ctx context.Context, d *sql.DB, query string, scan func(*sql.Rows) (T, error)) ([]T, error) {
	rows, err := d.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func writeUpstream(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream", "message": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
}
