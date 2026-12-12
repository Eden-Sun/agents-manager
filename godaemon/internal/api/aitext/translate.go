package aitext

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate"
)

type questionOptionIn struct {
	_           struct{} `serde:"PqOptIn"`
	Label       string   `json:"label" serde:"default"`
	Description string   `json:"description" serde:"default"`
}

type questionIn struct {
	_        struct{}           `serde:"PqIn"`
	Header   string             `json:"header" serde:"default"`
	Question string             `json:"question" serde:"default"`
	Options  []questionOptionIn `json:"options" serde:"default"`
}

type questionsBody struct {
	_         struct{}     `serde:"PendingQuestionTranslateBody"`
	Questions []questionIn `json:"questions" serde:"default"`
}

func postTranslate(rt *Runtime, user bool, w http.ResponseWriter, r *http.Request) {
	var force, again *bool
	if !axumbody.Path(w, r, "id") || !axumbody.Query(w, r, axumjson.OptionBool("force", &force), axumjson.OptionBool("retranslate", &again)) {
		return
	}
	body, failed := rt.Translate.PostTranslate(r.Context(), user, r.PathValue("id"), force != nil && *force, again != nil && *again)
	respond(w, body, failed)
}

func postTranslateReport(rt *Runtime, user bool, w http.ResponseWriter, r *http.Request) {
	if !axumbody.Path(w, r, "id") {
		return
	}
	body, failed := rt.Translate.PostTranslateReport(r.Context(), user, r.PathValue("id"))
	respond(w, body, failed)
}

func postQuestions(rt *Runtime, user bool, w http.ResponseWriter, r *http.Request) {
	var b questionsBody
	if !axumbody.Read(w, r, &b) {
		return
	}
	questions := make([]msgtranslate.Question, len(b.Questions))
	for i, q := range b.Questions {
		options := make([]msgtranslate.QuestionOption, len(q.Options))
		for j, o := range q.Options {
			options[j] = msgtranslate.QuestionOption{Label: o.Label, Description: o.Description}
		}
		questions[i] = msgtranslate.Question{Header: q.Header, Question: q.Question, Options: options}
	}
	body, failed := rt.Translate.PostPendingQuestionTranslate(r.Context(), user, questions)
	respond(w, body, failed)
}
