package c2

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

var store atomic.Pointer[sql.DB]

func Bind(d *sql.DB) {
	store.Store(d)
}

var capabilityList = []string{"resume_native_start", "herdr_maintenance", "service_principals", "swap_restart_window"}

const modelModeMessage = "全域模型用法模式已廢棄，不再生效。"

type identityRow struct {
	Host     string `json:"host"`
	Kind     string `json:"kind"`
	Identity string `json:"identity"`
}

type agyKickstartRow struct {
	Host     string `json:"host"`
	Identity string `json:"identity"`
}

type identityPrefsBody struct {
	Disabled             []identityRow     `json:"disabled"`
	AgyKickstartDisabled []agyKickstartRow `json:"agy_kickstart_disabled"`
}

type kindRow struct {
	Host string `json:"host"`
	Kind string `json:"kind"`
}

type kindPrefsBody struct {
	Disabled []kindRow `json:"disabled"`
}

func init() {
	routes.Register(http.MethodGet, "/api/capabilities", auth.Require(auth.User, auth.Bot)(http.HandlerFunc(capabilities)))
	routes.Register(http.MethodGet, "/api/model-mode", auth.Require(auth.User)(http.HandlerFunc(modelMode)))
	routes.Register(http.MethodGet, "/api/identity-prefs", auth.Require(auth.User, auth.Bot)(http.HandlerFunc(identityPrefs)))
	routes.Register(http.MethodGet, "/api/kind-prefs", auth.Require(auth.User, auth.Bot)(http.HandlerFunc(kindPrefs)))
}

func capabilities(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"capabilities": capabilityList})
}

func modelMode(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"deprecated": true, "effective": false, "message": modelModeMessage})
}

func identityPrefs(w http.ResponseWriter, r *http.Request) {
	d, ok := bound(w)
	if !ok {
		return
	}
	disabled, err := listRows(r.Context(), d,
		`SELECT host, kind, identity FROM identity_prefs WHERE disabled = 1 ORDER BY host, kind, identity`,
		func(rows *sql.Rows) (identityRow, error) {
			var v identityRow
			err := rows.Scan(&v.Host, &v.Kind, &v.Identity)
			return v, err
		})
	if err != nil {
		writeUpstream(w, err)
		return
	}
	kick, err := listRows(r.Context(), d,
		`SELECT host, identity FROM identity_prefs WHERE kind = 'agy' AND agy_kickstart_disabled = 1 ORDER BY host, identity`,
		func(rows *sql.Rows) (agyKickstartRow, error) {
			var v agyKickstartRow
			err := rows.Scan(&v.Host, &v.Identity)
			return v, err
		})
	if err != nil {
		writeUpstream(w, err)
		return
	}
	writeJSON(w, http.StatusOK, identityPrefsBody{Disabled: disabled, AgyKickstartDisabled: kick})
}

func kindPrefs(w http.ResponseWriter, r *http.Request) {
	d, ok := bound(w)
	if !ok {
		return
	}
	disabled, err := listRows(r.Context(), d,
		`SELECT host, kind FROM kind_prefs WHERE disabled = 1 ORDER BY host, kind`,
		func(rows *sql.Rows) (kindRow, error) {
			var v kindRow
			err := rows.Scan(&v.Host, &v.Kind)
			return v, err
		})
	if err != nil {
		writeUpstream(w, err)
		return
	}
	writeJSON(w, http.StatusOK, kindPrefsBody{Disabled: disabled})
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
