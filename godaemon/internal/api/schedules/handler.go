package schedules

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const group = "schedules"

func init() {
	deps.Route("/api/schedules/holidays", deps.UserOnly, http.HandlerFunc(scheduleHolidays))
	deps.Route("/api/schedules/{id}", deps.UserAndBot, http.HandlerFunc(scheduleGet))
	deps.Route("/api/schedules/{id}/history", deps.UserAndBot, http.HandlerFunc(scheduleHistory))
	deps.RouteWrite(http.MethodPost, "/api/projects/{id}/schedules", group, deps.UserOnly, http.HandlerFunc(createSchedule))
	deps.RouteWrite(http.MethodPost, "/api/projects/{id}/schedules/rebind", group, deps.UserOnly, http.HandlerFunc(rebindSchedules))
	deps.RouteWrite(http.MethodPatch, "/api/schedules/{id}", group, deps.UserAndBot, http.HandlerFunc(patchSchedule))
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

type patchBodyVerdict int

const (
	patchBodyOK patchBodyVerdict = iota
	patchBodyForbidden
	patchBodyBroken
)

func patchRestricted(p auth.Principal, ok bool) bool {
	return !ok || p.Kind != auth.User
}

func checkPatchBody(raw []byte) patchBodyVerdict {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		if err == io.EOF {
			return patchBodyForbidden
		}
		return patchBodyBroken
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return patchBodyForbidden
	}
	seen := map[string]bool{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return patchBodyBroken
		}
		key, _ := kt.(string)
		norm := strings.ToLower(key)
		if seen[norm] {
			return patchBodyForbidden
		}
		seen[norm] = true
		if norm != "spec" && norm != "tz" && norm != "enabled" {
			return patchBodyForbidden
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return patchBodyBroken
		}
	}
	if _, err := dec.Token(); err != nil {
		return patchBodyBroken
	}
	if len(bytes.TrimSpace(raw[dec.InputOffset():])) > 0 {
		return patchBodyForbidden
	}
	return patchBodyOK
}

func patchSchedule(w http.ResponseWriter, r *http.Request) {
	api, ok := service(w, r)
	if !ok {
		return
	}
	restore := keepBody(r)
	principal, principalOK := auth.FromContext(r.Context())
	restricted := patchRestricted(principal, principalOK)
	var before *schedules.Schedule
	if restricted {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			apierr.JSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "user_only"})
			return
		}
		verdict := checkPatchBody(raw)
		if verdict == patchBodyForbidden {
			apierr.JSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "user_only"})
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		if verdict == patchBodyBroken {
			var probe schedules.PatchInput
			if !axumbody.Read(w, r, &probe) {
				return
			}
			apierr.JSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "user_only"})
			return
		}
		head, herr := api.Head(r.Context(), r.PathValue("id"))
		if herr != nil || head == nil {
			if herr != nil {
				herr.Write(w)
			} else {
				apierr.JSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "user_only"})
			}
			return
		}
		before = head
	}
	var in schedules.PatchInput
	if !axumbody.Read(w, r, &in) {
		return
	}
	in.Restricted = restricted
	v, e := api.Patch(r.Context(), r.PathValue("id"), in)
	if e != nil {
		writeBaseErr(w, r, e, restore)
		return
	}
	if restricted && before != nil {
		logRestrictedPatch(r.Context(), api.Head, principal, before, in)
	}
	writeOK(w, v)
}

func logRestrictedPatch(ctx context.Context, head func(context.Context, string) (*schedules.Schedule, *apierr.Error), principal auth.Principal, before *schedules.Schedule, in schedules.PatchInput) {
	newSpec := ""
	if in.Spec != nil {
		if b, err := serdejson.MarshalString(in.Spec); err == nil {
			newSpec = b
		}
	}
	newTZ := ""
	if in.TZ != nil {
		newTZ = *in.TZ
	}
	newEnabled := false
	if in.Enabled != nil {
		newEnabled = *in.Enabled
	}
	if after, herr := head(context.WithoutCancel(ctx), before.ID); herr == nil && after != nil {
		newSpec = after.SpecJSON
		newTZ = after.TZ
		newEnabled = after.Enabled == 1
	}
	slog.Info("agm schedule patch applied",
		"code", before.Code(), "id", before.ID, "bot_id", principal.BotID,
		"old_spec", before.SpecJSON, "new_spec", newSpec,
		"old_tz", before.TZ, "new_tz", newTZ,
		"old_enabled", before.Enabled == 1, "new_enabled", newEnabled)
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
