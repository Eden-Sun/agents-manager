package c7

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

var store atomic.Pointer[sql.DB]

func Bind(d *sql.DB) {
	store.Store(d)
}

const maxHistoryLimit = 100

type draft struct {
	Key       string `json:"key"`
	Text      string `json:"text"`
	Rev       int64  `json:"rev"`
	UpdatedAt string `json:"updated_at"`
}

type intent struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"`
	SubjectID   string  `json:"subject_id"`
	Host        string  `json:"host"`
	PayloadJSON string  `json:"payload_json"`
	Step        *string `json:"step"`
	Status      string  `json:"status"`
	OwnerBoot   *string `json:"owner_boot"`
	Attempts    int64   `json:"attempts"`
	LastError   *string `json:"last_error"`
	CreatedAt   string  `json:"created_at"`
	UpdatedAt   string  `json:"updated_at"`
	ExpiresAt   string  `json:"expires_at"`
}

type scheduleDetail struct {
	dbview.Schedule
	Recent []dbview.OccurrenceView `json:"recent"`
}

func init() {
	routes.Register(http.MethodGet, "/api/drafts", auth.Require(auth.User)(http.HandlerFunc(drafts)))
	routes.Register(http.MethodGet, "/api/intents", auth.Require(auth.User)(http.HandlerFunc(intents)))
	routes.Register(http.MethodGet, "/api/panes", auth.Require(auth.User)(http.HandlerFunc(panes)))
	routes.Register(http.MethodGet, "/api/schedules/{id}", auth.Require(auth.User, auth.Bot)(http.HandlerFunc(scheduleGet)))
	routes.Register(http.MethodGet, "/api/schedules/{id}/history", auth.Require(auth.User, auth.Bot)(http.HandlerFunc(scheduleHistory)))
}

func drafts(w http.ResponseWriter, r *http.Request) {
	d, ok := bound(w)
	if !ok {
		return
	}
	rows, err := listRows(r.Context(), d, `SELECT key, text, rev, updated_at FROM composer_drafts WHERE text <> '' ORDER BY key`,
		func(rows *sql.Rows) (draft, error) {
			var v draft
			err := rows.Scan(&v.Key, &v.Text, &v.Rev, &v.UpdatedAt)
			return v, err
		})
	if err != nil {
		writeUpstream(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"drafts": rows})
}

func intents(w http.ResponseWriter, r *http.Request) {
	d, ok := bound(w)
	if !ok {
		return
	}
	rows, err := listRows(r.Context(), d, `SELECT id, kind, subject_id, host, payload_json, step, status, owner_boot, attempts, last_error, created_at, updated_at, expires_at
		FROM intents ORDER BY created_at DESC LIMIT 100`,
		func(rows *sql.Rows) (intent, error) {
			var v intent
			var step, owner, lastErr sql.NullString
			err := rows.Scan(&v.ID, &v.Kind, &v.SubjectID, &v.Host, &v.PayloadJSON, &step, &v.Status, &owner, &v.Attempts, &lastErr, &v.CreatedAt, &v.UpdatedAt, &v.ExpiresAt)
			v.Step = dbview.NullStr(step)
			v.OwnerBoot = dbview.NullStr(owner)
			v.LastError = dbview.NullStr(lastErr)
			return v, err
		})
	if err != nil {
		writeUpstream(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"intents": rows})
}

func panes(w http.ResponseWriter, r *http.Request) {
	d, ok := bound(w)
	if !ok {
		return
	}
	unowned := r.URL.Query().Get("unowned")
	onlyUnowned := unowned == "1" || unowned == "true"
	var list []dbview.Pane
	var err error
	if onlyUnowned {
		list, err = dbview.Panes(r.Context(), d, `WHERE owned_by = 'none' ORDER BY host, scratch DESC, pane_id`)
	} else {
		list, err = dbview.Panes(r.Context(), d, `ORDER BY host, kind, pane_id`)
	}
	if err != nil {
		writeUpstream(w, err)
		return
	}
	aliases, err := dbview.Aliases(r.Context(), d)
	if err != nil {
		writeUpstream(w, err)
		return
	}
	if err := dbview.ApplyAliases(list, aliases); err != nil {
		writeUpstream(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"panes": list})
}

func scheduleGet(w http.ResponseWriter, r *http.Request) {
	d, ok := bound(w)
	if !ok {
		return
	}
	ctx := r.Context()
	id, err := dbview.ResolveKey(ctx, d, r.PathValue("id"))
	if err != nil {
		writeUpstream(w, err)
		return
	}
	sc, err := dbview.ScanSchedule(d.QueryRowContext(ctx,
		`SELECT `+dbview.ScheduleColumns+` FROM schedules WHERE id = ? AND deleted_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "what": "schedule"})
		return
	}
	if err != nil {
		writeUpstream(w, err)
		return
	}
	if err := dbview.Enrich(ctx, d, &sc); err != nil {
		writeUpstream(w, err)
		return
	}
	recent, err := dbview.History(ctx, d, sc.ID, 10, 0)
	if err != nil {
		writeUpstream(w, err)
		return
	}
	writeJSON(w, http.StatusOK, scheduleDetail{Schedule: sc, Recent: recent})
}

func scheduleHistory(w http.ResponseWriter, r *http.Request) {
	d, ok := bound(w)
	if !ok {
		return
	}
	ctx := r.Context()
	id, err := dbview.ResolveKey(ctx, d, r.PathValue("id"))
	if err != nil {
		writeUpstream(w, err)
		return
	}
	var exists string
	err = d.QueryRowContext(ctx, `SELECT id FROM schedules WHERE id = ?`, id).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "what": "schedule"})
		return
	}
	if err != nil {
		writeUpstream(w, err)
		return
	}
	limit, offset, ok := historyParams(w, r)
	if !ok {
		return
	}
	occs, err := dbview.History(ctx, d, id, limit, offset)
	if err != nil {
		writeUpstream(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"occurrences": occs, "limit": limit, "offset": offset})
}

func historyParams(w http.ResponseWriter, r *http.Request) (int64, int64, bool) {
	limit, offset := int64(20), int64(0)
	q := r.URL.Query()
	if v := q.Get("limit"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": "limit 要是整數"})
			return 0, 0, false
		}
		limit = n
	}
	if v := q.Get("offset"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": "offset 要是整數"})
			return 0, 0, false
		}
		offset = n
	}
	if limit < 1 || limit > maxHistoryLimit || offset < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": "limit 要在 1 到 100 之間，offset 不能是負的"})
		return 0, 0, false
	}
	return limit, offset, true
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
