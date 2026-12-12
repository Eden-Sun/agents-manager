package aitext

import (
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func queryFlag(q url.Values, name string) (value, ok bool) {
	values := q[name]
	switch {
	case len(values) == 0:
		return false, true
	case len(values) > 1:
		return false, false
	}
	return values[0] == "true", values[0] == "true" || values[0] == "false"
}

func postTranslate(rt *Runtime, user bool, w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	force, forceOK := queryFlag(q, "force")
	again, againOK := queryFlag(q, "retranslate")
	if err != nil || !forceOK || !againOK {
		deps.Proxy(w, r)
		return
	}
	body, failed := rt.Translate.PostTranslate(r.Context(), user, r.PathValue("id"), force, again)
	respond(w, body, failed)
}

func postTranslateReport(rt *Runtime, user bool, w http.ResponseWriter, r *http.Request) {
	body, failed := rt.Translate.PostTranslateReport(r.Context(), user, r.PathValue("id"))
	respond(w, body, failed)
}

func postQuestions(rt *Runtime, user bool, w http.ResponseWriter, r *http.Request) {
	var raw json.RawMessage
	var questions []msgtranslate.Question
	if !axumjson.Decode(r, map[string]axumjson.Field{"questions": {Dst: &raw}}) ||
		(raw != nil && serdejson.UnmarshalWithOptions(raw, &questions, serdejson.UnmarshalOptions{DefaultMissingFields: true}) != nil) {
		deps.Proxy(w, r)
		return
	}
	body, failed := rt.Translate.PostPendingQuestionTranslate(r.Context(), user, questions)
	respond(w, body, failed)
}
