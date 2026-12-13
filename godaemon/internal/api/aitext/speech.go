package aitext

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/speech"
)

func postSpeech(rt *Runtime, user bool, w http.ResponseWriter, r *http.Request) {
	if !axumbody.Path(w, r, "id") {
		return
	}
	if rt.Speech == nil {
		writeSorted(w, speech.ErrDisabled.Status, speech.ErrDisabled.Body())
		return
	}
	out, err := rt.Speech.Speak(r.Context(), user, r.PathValue("id"))
	if err != nil {
		var failed speech.Error
		if !errors.As(err, &failed) {
			failed = speech.ErrUpstream
		}
		writeSorted(w, failed.Status, failed.Body())
		return
	}
	h := w.Header()
	h.Set("Content-Type", "audio/mpeg")
	h.Set("Content-Length", strconv.Itoa(len(out.Bytes)))
	h.Set("Cache-Control", "private, max-age=86400")
	h.Set("X-Speech-Truncated", strconv.FormatBool(out.Truncated))
	cache := "miss"
	if out.Cached {
		cache = "hit"
	}
	h.Set("X-Speech-Cache", cache)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out.Bytes)
}
