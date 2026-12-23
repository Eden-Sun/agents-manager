package httpx

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func ReadDB(w http.ResponseWriter) (*sql.DB, bool) {
	d := deps.DB()
	if d == nil {
		EncodeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable", "message": "唯讀資料庫尚未綁定"})
		return nil, false
	}
	return d, true
}

func ListRows[T any](ctx context.Context, d *sql.DB, query string, scan func(*sql.Rows) (T, error)) ([]T, error) {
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

func Upstream(w http.ResponseWriter, err error) {
	EncodeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream", "message": err.Error()})
}
