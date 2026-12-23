package c7

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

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

func init() {
	deps.Route("/api/drafts", deps.UserOnly, http.HandlerFunc(drafts))
	deps.Route("/api/intents", deps.UserOnly, http.HandlerFunc(intents))
	deps.Route("/api/panes", deps.UserOnly|deps.LiveService, http.HandlerFunc(panes))
}

func drafts(w http.ResponseWriter, r *http.Request) {
	d, ok := bound(w)
	if !ok {
		return
	}
	rows, err := listRows(r.Context(), d, `SELECT key, text, rev, updated_at FROM composer_drafts WHERE text <> '' ORDER BY key`,
		func(rows *sql.Rows) (draft, error) {
			var v draft
			err := rows.Scan(db.StrictDests(&v.Key, &v.Text, &v.Rev, &v.UpdatedAt)...)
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
			err := rows.Scan(db.StrictDests(&v.ID, &v.Kind, &v.SubjectID, &v.Host, &v.PayloadJSON, &step, &v.Status, &owner, &v.Attempts, &lastErr, &v.CreatedAt, &v.UpdatedAt, &v.ExpiresAt)...)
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
	unowned := ""
	for _, pair := range axumjson.ParsePairs(r.URL.RawQuery) {
		if pair[0] == "unowned" {
			unowned = pair[1]
		}
	}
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

func bound(w http.ResponseWriter) (*sql.DB, bool) {
	d := deps.DB()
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
	httpx.EncodeJSON(w, status, v)
}
