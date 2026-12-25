package schedules

import (
	"bytes"
	"io"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
)

const group = "schedules"

func init() {
	deps.Route("/api/schedules/holidays", deps.UserOnly, http.HandlerFunc(scheduleHolidays))
	deps.Route("/api/schedules/{id}", deps.UserAndBot, http.HandlerFunc(scheduleGet))
	deps.Route("/api/schedules/{id}/history", deps.UserAndBot, http.HandlerFunc(scheduleHistory))
	deps.RouteWrite(http.MethodPost, "/api/projects/{id}/schedules", group, deps.UserOnly, http.HandlerFunc(createSchedule))
	deps.RouteWrite(http.MethodPost, "/api/projects/{id}/schedules/rebind", group, deps.UserOnly, http.HandlerFunc(rebindSchedules))
	deps.RouteWrite(http.MethodPatch, "/api/schedules/{id}", group, deps.UserOnly, http.HandlerFunc(patchSchedule))
	deps.RouteWrite(http.MethodDelete, "/api/schedules/{id}", group, deps.UserOnly, http.HandlerFunc(deleteSchedule))
	deps.RouteWrite(http.MethodPost, "/api/schedules/{id}/run", group, deps.UserOnly, http.HandlerFunc(runSchedule))
}

func service(w http.ResponseWriter, r *http.Request) (*schedules.API, bool) {
	wired := current.Load()
	if deps.Current() == nil || wired == nil {
		deps.NotWired(w, r)
		return nil, false
	}
	return wired.api, axumbody.Path(w, r, "id")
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
		deps.NotWired(w, r)
		return
	}
	e.Write(w)
}

type rebindIn struct {
	_           struct{} `serde:"RebindIn"`
	ScheduleIDs []string `json:"schedule_ids"`
	BotID       string   `json:"bot_id"`
}

type runIn struct {
	_               struct{} `serde:"RunIn"`
	ClientRequestID *string  `json:"client_request_id" serde:"default"`
	DryRun          bool     `json:"dry_run" serde:"default"`
}

func writeOK(w http.ResponseWriter, v any) {
	apierr.JSON(w, http.StatusOK, v)
}

func scheduleHolidays(w http.ResponseWriter, r *http.Request) {
	if deps.Current() == nil || current.Load() == nil {
		deps.NotWired(w, r)
		return
	}
	writeOK(w, schedules.HolidayCalendar())
}

func createSchedule(w http.ResponseWriter, r *http.Request) {
	api, ok := service(w, r)
	if !ok {
		return
	}
	restore := keepBody(r)
	in := schedules.DefaultCreateInput()
	if !axumbody.Read(w, r, &in) {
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
	var body rebindIn
	if !axumbody.Read(w, r, &body) {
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
	if !axumbody.Read(w, r, &in) {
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
	var body runIn
	if !axumbody.Read(w, r, &body) {
		return
	}
	in := schedules.RunInput{DryRun: body.DryRun}
	if body.ClientRequestID != nil {
		if e := schedules.CheckCRID(*body.ClientRequestID); e != nil {
			e.Write(w)
			return
		}
		in.ClientRequestID = *body.ClientRequestID
	}
	out, e := api.RunNow(r.Context(), r.PathValue("id"), in)
	if e != nil {
		e.Write(w)
		return
	}
	writeOK(w, out)
}
