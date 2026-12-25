package aitext

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func postLeavePhone(rt *Runtime, user bool, w http.ResponseWriter, r *http.Request) {
	if !user {
		respond(w, nil, &apierr.Error{Status: http.StatusForbidden, Body: map[string]any{"error": "forbidden", "reason": "user_only"}})
		return
	}
	if rt.Phone == nil || rt.Calls == nil {
		deps.NotReady(w, r)
		return
	}
	id := r.PathValue("id")
	if !rt.Phone.Leave(id) {
		respond(w, nil, &apierr.Error{Status: http.StatusConflict, Body: map[string]any{"error": "conflict", "reason": "phone_mode_off"}})
		return
	}
	rt.Calls.HangUp(id)
	writeSorted(w, http.StatusAccepted, map[string]any{"mode": voicecall.PhoneReturning})
}
