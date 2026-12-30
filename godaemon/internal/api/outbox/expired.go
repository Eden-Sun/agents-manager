package outbox

import (
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	outboxremote "github.com/Eden-Sun/agents-manager/godaemon/internal/outbox/remote"
)

func expiredKeepDays(d deps.Deps) int {
	return outbox.ExpiredKeepDaysOrDefault(d.OutboxExpiredKeepDays)
}

func expiredList(w http.ResponseWriter, r *http.Request) {
	d := *deps.Current()
	id := r.PathValue("id")
	keepDays := expiredKeepDays(d)
	if env := currentRemote(); env != nil {
		body, handled, err := outboxremote.ListExpiredFor(r.Context(), env, id, keepDays)
		if err != nil {
			writeRemoteErr(w, err)
			return
		}
		if handled {
			apierr.JSON(w, http.StatusOK, body)
			return
		}
		if _, ok := outbox.ExpiredDirFor(d.DataDir, id); !ok {
			writeRemoteErr(w, lcNotFound("bot"))
			return
		}
	} else {
		if _, ok := lookupPlace(d, r, id); !ok {
			apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "bot"})
			return
		}
		if _, ok := outbox.ExpiredDirFor(d.DataDir, id); !ok {
			apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "bot"})
			return
		}
	}
	files, ok := outbox.ListExpiredLocal(d.DataDir, id, keepDays)
	if !ok {
		apierr.JSON(w, http.StatusOK, map[string]any{"files": []any{}, "keep_days": keepDays, "reason": "outbox_untrusted"})
		return
	}
	apierr.JSON(w, http.StatusOK, map[string]any{"files": files, "keep_days": keepDays})
}

func expiredRestore(w http.ResponseWriter, r *http.Request) {
	d := *deps.Current()
	id := r.PathValue("id")
	var name string
	if !axumjson.Decode(r, map[string]axumjson.Field{
		"name": {Dst: &name, Required: true},
	}) || name == "" {
		apierr.JSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": "name required"})
		return
	}
	if isAgyPath(name) {
		apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "file"})
		return
	}
	if env := currentRemote(); env != nil {
		target, err := outboxremote.ResolveTarget(r.Context(), env, id)
		if err != nil {
			writeRemoteErr(w, err)
			return
		}
		if target != nil {
			restored, err := outboxremote.RestoreExpired(r.Context(), target, name)
			if err != nil {
				writeRemoteErr(w, err)
				return
			}
			apierr.JSON(w, http.StatusOK, map[string]any{"restored_name": restored})
			return
		}
		if _, ok := outbox.ExpiredDirFor(d.DataDir, id); !ok {
			writeRemoteErr(w, lcNotFound("bot"))
			return
		}
	} else {
		if _, ok := lookupPlace(d, r, id); !ok {
			apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "bot"})
			return
		}
		if _, ok := outbox.ExpiredDirFor(d.DataDir, id); !ok {
			apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "bot"})
			return
		}
	}
	restored, err := outbox.RestoreExpiredLocal(d.DataDir, id, name)
	if err != nil {
		switch {
		case errors.Is(err, outbox.ErrGone):
			apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "file"})
		case errors.Is(err, outbox.ErrInvalid):
			apierr.JSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "reason": "outbox_untrusted"})
		case errors.Is(err, outbox.ErrChanged):
			writeRemoteErr(w, outboxremote.Changed())
		default:
			writeRemoteErr(w, lcUpstream(err.Error()))
		}
		return
	}
	apierr.JSON(w, http.StatusOK, map[string]any{"restored_name": restored})
}
