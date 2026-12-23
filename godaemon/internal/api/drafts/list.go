package drafts

import (
	"database/sql"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func list(w http.ResponseWriter, r *http.Request) {
	d, ok := httpx.ReadDB(w)
	if !ok {
		return
	}
	rows, err := httpx.ListRows(r.Context(), d, `SELECT key, text, rev, updated_at FROM composer_drafts WHERE text <> '' ORDER BY key`,
		func(rows *sql.Rows) (draft, error) {
			var v draft
			err := rows.Scan(db.StrictDests(&v.Key, &v.Text, &v.Rev, &v.UpdatedAt)...)
			return v, err
		})
	if err != nil {
		httpx.Upstream(w, err)
		return
	}
	httpx.EncodeJSON(w, http.StatusOK, map[string]any{"drafts": rows})
}
