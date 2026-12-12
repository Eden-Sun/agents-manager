package msgtranslate

import (
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

func survey() []Question {
	return []Question{
		{Header: "Deploy", Question: "Which branch should I deploy?", Options: []QuestionOption{{Label: "main", Description: "The stable branch"}, {Label: "dev", Description: ""}}},
		{Header: "", Question: "Run `cargo test` first?", Options: nil},
	}
}

const surveyReply = `{"questions":[{"id":"q0","header":"部署","question":"要部署哪個分支？","options":[{"id":"q0-o0","label":"main","description":"穩定分支"},{"id":"q0-o1","label":"dev","description":""}]},{"id":"q1","header":"","question":" 先跑 ` + "`cargo test`" + ` 嗎？ ","options":[]}]}`

func TestAQuestionnaireIsOneCallMappedByIDAndCached(t *testing.T) {
	r := newRig(t, surveyReply)
	out, err := r.TranslateQuestions(bg, survey())
	if err != nil || out["cached"] != false || out["model"] != "claude-haiku-5-5" || r.api.n() != 1 {
		t.Fatal(out, err)
	}
	c := r.api.calls[0]
	if c.req.Prompt != `{"questions":[{"header":"Deploy","id":"q0","options":[{"description":"The stable branch","id":"q0-o0","label":"main"},{"description":"","id":"q0-o1","label":"dev"}],"question":"Which branch should I deploy?"},{"header":"","id":"q1","options":[],"question":"Run `+"`cargo test`"+` first?"}]}` {
		t.Fatal(c.req.Prompt)
	}
	if *c.req.System != pqSystem || c.req.MaxTokens != 6000 || c.req.Format.(map[string]any)["required"].([]any)[0] != "questions" || c.req.UseCase != UseCase {
		t.Fatal(c.req)
	}
	qs := out["questions"].([]any)
	q1 := qs[1].(map[string]any)
	if len(qs) != 2 || qs[0].(map[string]any)["header"] != "部署" || q1["question"] != "先跑 `cargo test` 嗎？" || len(q1["options"].([]any)) != 0 {
		t.Fatal(qs)
	}
	again, err := r.TranslateQuestions(bg, survey())
	if err != nil || again["cached"] != true || again["cost_usd"] == nil || r.api.n() != 1 || len(again["questions"].([]any)) != 2 {
		t.Fatal(again, err)
	}
	entries, _ := os.ReadDir(r.DataDir + "/" + CacheDir)
	raw, _ := os.ReadFile(r.DataDir + "/" + CacheDir + "/" + entries[0].Name())
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "pq-") || !strings.HasPrefix(string(raw), `{"questions":[{"header":"部署","id":"q0",`) || !strings.HasSuffix(string(raw), `"model":"claude-haiku-5-5","prompt_version":"1","cost_usd":4e-6}`) {
		t.Fatal(string(raw))
	}
}

func TestTheSameQuestionnaireInFlightMakesOneUpstreamCall(t *testing.T) {
	r := newRig(t, surveyReply)
	r.api.gate = make(chan struct{})
	done := make(chan bool, 3)
	for i := 0; i < 3; i++ {
		go func() {
			out, err := r.TranslateQuestions(bg, survey())
			done <- err == nil && len(out["questions"].([]any)) == 2
		}()
	}
	close(r.api.gate)
	for i := 0; i < 3; i++ {
		if !<-done {
			t.Fatal("每個呼叫都拿到結果")
		}
	}
	if r.api.n() != 1 {
		t.Fatal(r.api.n())
	}
}

func TestMismatchedRepliesAreRejectedAndNotCached(t *testing.T) {
	for name, reply := range map[string]string{
		"id":           strings.Replace(surveyReply, `"id":"q1"`, `"id":"q9"`, 1),
		"option id":    strings.Replace(surveyReply, `"id":"q0-o1"`, `"id":"q0-o7"`, 1),
		"count":        `{"questions":[]}`,
		"option count": strings.Replace(surveyReply, `,{"id":"q0-o1","label":"dev","description":""}`, "", 1),
		"empty":        strings.Replace(surveyReply, `"部署"`, `" "`, 1),
		"missing":      strings.Replace(surveyReply, `"header":"部署",`, "", 1),
		"not json":     "抱歉",
	} {
		r := newRig(t, reply)
		_, err := r.TranslateQuestions(bg, survey())
		if err == nil || err.Status != 502 || !strings.HasPrefix(err.Body["message"].(string), "translate_failed: ") {
			t.Fatal(name, err)
		}
		if entries, _ := os.ReadDir(r.DataDir + "/" + CacheDir); len(entries) != 0 {
			t.Fatal(name, "不寫快取")
		}
	}
}

func TestTheQuestionnaireRouteIsUserOnlyBoundedAndNamesADisabledAPI(t *testing.T) {
	r := newRig(t, surveyReply)
	many := make([]Question, PQMaxQuestions+1)
	long := []Question{{Question: strings.Repeat("字", PQMaxChars+1)}}
	for name, c := range map[string]struct {
		user   bool
		qs     []Question
		status int
	}{"bot": {false, survey(), 403}, "none": {true, nil, 400}, "many": {true, many, 400}, "blank": {true, []Question{{}}, 400}, "long": {true, long, 422}} {
		_, err := r.PostPendingQuestionTranslate(bg, c.user, c.qs)
		if err == nil || err.Status != c.status || r.api.n() != 0 {
			t.Fatal(name, err)
		}
	}
	r.api.err = func(call) *claudeapi.Error { return &claudeapi.Error{Kind: claudeapi.KindDisabled} }
	if _, err := r.PostPendingQuestionTranslate(bg, true, survey()); err == nil || err.Status != 409 || err.Body["reason"] != "claude_api_not_configured" {
		t.Fatal(err)
	}
	r.api.err = nil
	if out, err := r.PostPendingQuestionTranslate(bg, true, survey()); err != nil || out["cached"] != false {
		t.Fatal(out, err)
	}
}
