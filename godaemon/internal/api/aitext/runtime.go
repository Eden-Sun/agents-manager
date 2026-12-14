package aitext

import (
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/speech"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/voice"
)

const group = "ai-text"

type Runtime struct {
	Translate *msgtranslate.Service
	Voice     *voice.Service
	Speech    *speech.Service
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) error {
	if rt.Translate == nil || rt.Voice == nil {
		return errors.New("aitext: Translate 與 Voice 都要給")
	}
	current.Store(&rt)
	return nil
}

func Reset() { current.Store(nil) }

func init() {
	route("/api/messages/{id}/translate", postTranslate)
	route("/api/messages/{id}/translate-report", postTranslateReport)
	route("/api/pending-questions/translate", postQuestions)
	route("/api/bots/{id}/voice/transcriptions", postTranscription)
	route("/api/messages/{id}/speech", postSpeech)
	deps.RouteStream("/api/bots/{id}/voice/live", group, http.HandlerFunc(voiceLive))
}

type handlerFunc func(rt *Runtime, user bool, w http.ResponseWriter, r *http.Request)

func route(pattern string, h handlerFunc) {
	deps.RouteWrite(http.MethodPost, pattern, group, deps.UserAndProxiedBot, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		p, ok := auth.FromContext(r.Context())
		h(rt, ok && p.Kind == auth.User, w, r)
	}))
}

func writeRaw(w http.ResponseWriter, status int, raw []byte, err error) {
	if err != nil {
		slog.Warn("ai-text 回應序列化失敗", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeSorted(w http.ResponseWriter, status int, body any) {
	raw, err := serdejson.MarshalSorted(body)
	writeRaw(w, status, raw, err)
}

func respond(w http.ResponseWriter, body map[string]any, failed *apierr.Error) {
	if failed != nil {
		writeSorted(w, failed.Status, failed.Body)
		return
	}
	writeSorted(w, http.StatusOK, body)
}
