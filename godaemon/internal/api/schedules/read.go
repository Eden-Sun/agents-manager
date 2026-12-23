package schedules

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

const maxHistoryLimit = 100

type scheduleDetail struct {
	dbview.Schedule
	Recent []dbview.OccurrenceView `json:"recent"`
}

func scheduleGet(w http.ResponseWriter, r *http.Request) {
	if !axumbody.Path(w, r, "id") {
		return
	}
	if BotReadStaysOnRust(r) {
		deps.Proxy(w, r)
		return
	}
	d, ok := httpx.ReadDB(w)
	if !ok {
		return
	}
	ctx := r.Context()
	id, err := dbview.ResolveKey(ctx, d, r.PathValue("id"))
	if err != nil {
		httpx.Upstream(w, err)
		return
	}
	sc, err := dbview.ScanSchedule(d.QueryRowContext(ctx,
		`SELECT `+dbview.ScheduleColumns+` FROM schedules WHERE id = ? AND deleted_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.EncodeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "what": "schedule"})
		return
	}
	if err != nil {
		httpx.Upstream(w, err)
		return
	}
	if err := dbview.Enrich(ctx, d, &sc); err != nil {
		httpx.Upstream(w, err)
		return
	}
	recent, err := dbview.History(ctx, d, sc.ID, 10, 0)
	if err != nil {
		httpx.Upstream(w, err)
		return
	}
	httpx.EncodeJSON(w, http.StatusOK, scheduleDetail{Schedule: sc, Recent: recent})
}

func scheduleHistory(w http.ResponseWriter, r *http.Request) {
	if !axumbody.Path(w, r, "id") {
		return
	}
	if BotReadStaysOnRust(r) {
		deps.Proxy(w, r)
		return
	}
	var limitPtr, offsetPtr *int64
	if !axumbody.Query(w, r, axumjson.OptionI64("limit", &limitPtr), axumjson.OptionI64("offset", &offsetPtr)) {
		return
	}
	d, ok := httpx.ReadDB(w)
	if !ok {
		return
	}
	ctx := r.Context()
	id, err := dbview.ResolveKey(ctx, d, r.PathValue("id"))
	if err != nil {
		httpx.Upstream(w, err)
		return
	}
	var exists string
	err = d.QueryRowContext(ctx, `SELECT id FROM schedules WHERE id = ?`, id).Scan(db.StrictDests(&exists)...)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.EncodeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "what": "schedule"})
		return
	}
	if err != nil {
		httpx.Upstream(w, err)
		return
	}
	limit, offset := int64(20), int64(0)
	if limitPtr != nil {
		limit = *limitPtr
	}
	if offsetPtr != nil {
		offset = *offsetPtr
	}
	if limit < 1 || limit > maxHistoryLimit || offset < 0 {
		httpx.EncodeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": "limit 要在 1 到 100 之間，offset 不能是負的"})
		return
	}
	occs, err := dbview.History(ctx, d, id, limit, offset)
	if err != nil {
		httpx.Upstream(w, err)
		return
	}
	httpx.EncodeJSON(w, http.StatusOK, map[string]any{"occurrences": occs, "limit": limit, "offset": offset})
}
