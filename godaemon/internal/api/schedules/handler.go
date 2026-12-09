package schedules

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
)

const group = "schedules"

const maxBody = 2 << 20

func init() {
	deps.RouteWrite(http.MethodPost, "/api/projects/{id}/schedules", group, deps.UserOnly, http.HandlerFunc(createSchedule))
	deps.RouteWrite(http.MethodPost, "/api/projects/{id}/schedules/rebind", group, deps.UserOnly, http.HandlerFunc(rebindSchedules))
	deps.RouteWrite(http.MethodPatch, "/api/schedules/{id}", group, deps.UserOnly, http.HandlerFunc(patchSchedule))
	deps.RouteWrite(http.MethodDelete, "/api/schedules/{id}", group, deps.UserOnly, http.HandlerFunc(deleteSchedule))
	deps.RouteWrite(http.MethodPost, "/api/schedules/{id}/run", group, deps.UserOnly, http.HandlerFunc(runSchedule))
}

func service(w http.ResponseWriter, r *http.Request) (*schedules.API, bool) {
	d := deps.Current()
	if d == nil || d.DB == nil {
		deps.Proxy(w, r)
		return nil, false
	}
	rw, err := db.SharedRW(d.DataDir)
	if err != nil {
		slog.Warn("排程寫入池開不起來，轉給 Rust", "error", err)
		deps.Proxy(w, r)
		return nil, false
	}
	store, err := db.NewCoreStore(rw)
	if err != nil {
		slog.Warn("排程 shadow 存取失敗，轉給 Rust", "error", err)
		deps.Proxy(w, r)
		return nil, false
	}
	runner := schedules.NewRunner(store, host{})
	return schedules.NewAPI(store, runner, host{}), true
}

func readBody(r *http.Request) ([]byte, *apierr.Error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return nil, &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "message": "請求內容讀不進來"}}
	}
	return raw, nil
}

func decodeBody(r *http.Request, v any) *apierr.Error {
	raw, e := readBody(r)
	if e != nil {
		return e
	}
	return unmarshalInto(raw, v)
}

func decodeOptionalBody(r *http.Request, v any) *apierr.Error {
	raw, e := readBody(r)
	if e != nil || len(raw) == 0 {
		return e
	}
	return unmarshalInto(raw, v)
}

func unmarshalInto(raw []byte, v any) *apierr.Error {
	if err := json.Unmarshal(raw, v); err != nil {
		return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "message": "請求內容不是合法的 JSON 物件"}}
	}
	return nil
}

func writeOK(w http.ResponseWriter, v any) {
	apierr.JSON(w, http.StatusOK, v)
}

func createSchedule(w http.ResponseWriter, r *http.Request) {
	api, ok := service(w, r)
	if !ok {
		return
	}
	in := schedules.DefaultCreateInput()
	if e := decodeBody(r, &in); e != nil {
		e.Write(w)
		return
	}
	s, e := api.Create(r.Context(), r.PathValue("id"), in)
	if e != nil {
		e.Write(w)
		return
	}
	writeOK(w, schedules.ScheduleJSON(s))
}

func rebindSchedules(w http.ResponseWriter, r *http.Request) {
	api, ok := service(w, r)
	if !ok {
		return
	}
	var body struct {
		ScheduleIDs []string `json:"schedule_ids"`
		BotID       string   `json:"bot_id"`
	}
	if e := decodeBody(r, &body); e != nil {
		e.Write(w)
		return
	}
	out, e := api.Rebind(r.Context(), r.PathValue("id"), body.ScheduleIDs, body.BotID)
	if e != nil {
		e.Write(w)
		return
	}
	writeOK(w, out)
}

func patchSchedule(w http.ResponseWriter, r *http.Request) {
	api, ok := service(w, r)
	if !ok {
		return
	}
	var in schedules.PatchInput
	if e := decodeBody(r, &in); e != nil {
		e.Write(w)
		return
	}
	v, e := api.Patch(r.Context(), r.PathValue("id"), in)
	if e != nil {
		e.Write(w)
		return
	}
	writeOK(w, v)
}

func deleteSchedule(w http.ResponseWriter, r *http.Request) {
	api, ok := service(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if e := api.Delete(r.Context(), id); e != nil {
		e.Write(w)
		return
	}
	writeOK(w, map[string]any{"ok": true, "id": id})
}

func runSchedule(w http.ResponseWriter, r *http.Request) {
	api, ok := service(w, r)
	if !ok {
		return
	}
	var body schedules.RunInput
	if e := decodeOptionalBody(r, &body); e != nil {
		e.Write(w)
		return
	}
	out, e := api.RunNow(r.Context(), r.PathValue("id"), body)
	if e != nil {
		e.Write(w)
		return
	}
	writeOK(w, out)
}
