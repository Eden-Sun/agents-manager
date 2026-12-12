package schedules

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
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

func BotReadStaysOnRust(r *http.Request) bool {
	p, _ := auth.FromContext(r.Context())
	_, bot := p.CallerBot()
	return bot && !deps.P2GroupEnabled(group)
}

func service(w http.ResponseWriter, r *http.Request) (*schedules.API, bool) {
	wired := current.Load()
	if deps.Current() == nil || wired == nil {
		deps.Proxy(w, r)
		return nil, false
	}
	return wired.api, true
}

type bodyReader struct {
	io.Reader
	io.Closer
}

func keepBody(r *http.Request) (restore func()) {
	if r.Body == nil {
		return func() {}
	}
	orig, read := r.Body, &bytes.Buffer{}
	r.Body = bodyReader{io.TeeReader(orig, read), orig}
	return func() { r.Body = bodyReader{io.MultiReader(read, orig), orig} }
}

func writeBaseErr(w http.ResponseWriter, r *http.Request, e *apierr.Error, restore func()) {
	if schedules.IsBaseNotPorted(e) {
		restore()
		deps.Proxy(w, r)
		return
	}
	e.Write(w)
}

func readBody(r *http.Request) ([]byte, *apierr.Error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return nil, &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "message": "請求內容讀不進來"}}
	}
	return raw, nil
}

func decodeBody(r *http.Request, v any, required ...string) *apierr.Error {
	raw, e := readBody(r)
	if e != nil {
		return e
	}
	if e := requireFields(raw, required...); e != nil {
		return e
	}
	return unmarshalInto(raw, v)
}

func requireFields(raw []byte, keys ...string) *apierr.Error {
	if !json.Valid(raw) {
		return badJSON()
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return unprocessable("請求內容必須是 JSON 物件")
	}
	for _, k := range keys {
		parent, child, nested := strings.Cut(k, ".")
		if !nested {
			if _, ok := m[k]; !ok {
				return unprocessable("缺少必填欄位：" + k)
			}
			continue
		}
		var sub map[string]json.RawMessage
		if json.Unmarshal(m[parent], &sub) != nil {
			return unprocessable("缺少必填欄位：" + k)
		}
		if _, ok := sub[child]; !ok {
			return unprocessable("缺少必填欄位：" + k)
		}
	}
	return nil
}

func badJSON() *apierr.Error {
	return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "message": "請求內容不是合法的 JSON"}}
}

func unprocessable(msg string) *apierr.Error {
	return &apierr.Error{Status: http.StatusUnprocessableEntity, Body: map[string]any{"error": "bad_request", "message": msg}}
}

func decodeOptionalBody(r *http.Request, v any) *apierr.Error {
	raw, e := readBody(r)
	if e != nil || len(raw) == 0 {
		return e
	}
	return unmarshalInto(raw, v)
}

func unmarshalInto(raw []byte, v any) *apierr.Error {
	if !json.Valid(raw) {
		return badJSON()
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return unprocessable("請求內容的欄位型別不對")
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
	restore := keepBody(r)
	in := schedules.DefaultCreateInput()
	if e := decodeBody(r, &in, "client_request_id", "name", "prompt", "bot_id", "tz", "spec", "spec.mode"); e != nil {
		e.Write(w)
		return
	}
	s, e := api.Create(r.Context(), r.PathValue("id"), in)
	if e != nil {
		writeBaseErr(w, r, e, restore)
		return
	}
	writeOK(w, schedules.ScheduleJSON(s))
}

func rebindSchedules(w http.ResponseWriter, r *http.Request) {
	api, ok := service(w, r)
	if !ok {
		return
	}
	restore := keepBody(r)
	var body struct {
		ScheduleIDs []string `json:"schedule_ids"`
		BotID       string   `json:"bot_id"`
	}
	if e := decodeBody(r, &body, "schedule_ids", "bot_id"); e != nil {
		e.Write(w)
		return
	}
	out, e := api.Rebind(r.Context(), r.PathValue("id"), body.ScheduleIDs, body.BotID)
	if e != nil {
		writeBaseErr(w, r, e, restore)
		return
	}
	writeOK(w, out)
}

func patchSchedule(w http.ResponseWriter, r *http.Request) {
	api, ok := service(w, r)
	if !ok {
		return
	}
	restore := keepBody(r)
	var in schedules.PatchInput
	if e := decodeBody(r, &in); e != nil {
		e.Write(w)
		return
	}
	v, e := api.Patch(r.Context(), r.PathValue("id"), in)
	if e != nil {
		writeBaseErr(w, r, e, restore)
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
