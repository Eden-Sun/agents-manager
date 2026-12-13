package judge

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	AskVerdict          = "ask_option"
	SuggestThreshold    = 0.7
	SuggestMargin       = 0.15
	AskEvent            = "pending_question_hint"
	maxAskQuestions     = 4
	maxAskOptions       = 8
	askPromptChars      = 2000
	askPromptReadChars  = 200000
	askQuestionChars    = 400
	askLabelChars       = 120
	askDescriptionChars = 300
)

type AskedOption struct {
	Label       string
	Description string
}

type AskedQuestion struct {
	Index    int
	Question string
	Options  []AskedOption
}

func Askable(input map[string]any) []AskedQuestion {
	qs, _ := input["questions"].([]any)
	var out []AskedQuestion
	for i, raw := range qs {
		if i >= maxAskQuestions {
			break
		}
		q, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if multi, _ := q["multiSelect"].(bool); multi {
			continue
		}
		question := strings.TrimSpace(stringOf(q["question"]))
		rawOpts, _ := q["options"].([]any)
		if question == "" || len(rawOpts) < 2 || len(rawOpts) > maxAskOptions {
			continue
		}
		opts := make([]AskedOption, 0, len(rawOpts))
		complete := true
		for _, ro := range rawOpts {
			o, ok := ro.(map[string]any)
			label := ""
			if ok {
				label = strings.TrimSpace(stringOf(o["label"]))
			}
			if label == "" {
				complete = false
				break
			}
			opts = append(opts, AskedOption{Label: label, Description: strings.TrimSpace(stringOf(o["description"]))})
		}
		if complete {
			out = append(out, AskedQuestion{Index: i, Question: question, Options: opts})
		}
	}
	return out
}

func stringOf(v any) string {
	s, _ := v.(string)
	return s
}

func milli(x float64) int64 {
	return int64(math.Round(x * 1000))
}

func Suggest(scores []float64) (int, bool) {
	if len(scores) < 2 {
		return 0, false
	}
	top := 0
	for i, s := range scores {
		if s > scores[top] {
			top = i
		}
	}
	second := math.Inf(-1)
	for i, s := range scores {
		if i != top && s > second {
			second = s
		}
	}
	ok := milli(scores[top]) >= milli(SuggestThreshold) && milli(scores[top])-milli(second) >= milli(SuggestMargin)
	return top, ok
}

func askKey(q AskedQuestion, option int) string {
	return fmt.Sprintf("q%d_%c", q.Index+1, rune('a'+option))
}

func lastChars(text string, max int) string {
	n := utf8.RuneCountInString(text)
	if n <= max {
		return text
	}
	r := []rune(text)
	return string(r[n-max:])
}

func promptTail(raw string) string {
	masked := Mask(lastChars(strings.TrimSpace(raw), askPromptReadChars))
	return lastChars(strings.TrimSpace(masked), askPromptChars)
}

func AskRequestBody(model, prompt string, questions []AskedQuestion) map[string]any {
	stateQs := make([]map[string]any, 0, len(questions))
	asked := map[string]any{}
	for _, q := range questions {
		opts := make([]map[string]any, 0, len(q.Options))
		for i, o := range q.Options {
			opts = append(opts, map[string]any{
				"id":          string(rune('a' + i)),
				"label":       Mask(truncate(o.Label, askLabelChars)),
				"description": Mask(truncate(o.Description, askDescriptionChars)),
			})
		}
		stateQs = append(stateQs, map[string]any{
			"id":       fmt.Sprintf("q%d", q.Index+1),
			"question": Mask(truncate(q.Question, askQuestionChars)),
			"options":  opts,
		})
		for i := range q.Options {
			asked[askKey(q, i)] = map[string]any{
				"type": "noul",
				"instructions": map[string]any{
					"question": fmt.Sprintf("`user_prompt` is what the user last asked this agent to do. The agent has stopped to ask the user the multiple-choice question with id `q%d` in `questions`. Would the user pick the option with id `%c` of that question?", q.Index+1, rune('a'+i)),
					"focus":    "Decide only from what the user wrote in `user_prompt` and the wording of the question and its options. An option being listed first, or marked as recommended by the agent, is not evidence. If the user's words do not favour this option over the other options of the same question, answer false.",
				},
				"criteria": map[string]any{
					"true":  "The user's instructions clearly favour this option over the other options of the same question",
					"false": "The instructions do not decide between the options, favour another option, or this option is a poor fit",
				},
			}
		}
	}
	return map[string]any{
		"model":     model,
		"state":     map[string]any{"user_prompt": prompt, "questions": stateQs},
		"questions": asked,
	}
}

type askAnswer struct {
	scores [][]float64
	model  *string
	tokens *int64
}

func parseAskAnswer(body []byte, questions []AskedQuestion) (askAnswer, error) {
	v, err := serdejson.DecodeAny(string(body))
	if err != nil {
		return askAnswer{}, fmt.Errorf("response was not json: %w", err)
	}
	var out askAnswer
	for _, q := range questions {
		row := make([]float64, 0, len(q.Options))
		for i := range q.Options {
			key := askKey(q, i)
			p, ok := asF64(member(member(member(v, "answers"), key), "noul"))
			if !ok || math.IsNaN(p) || math.IsInf(p, 0) || p < 0 || p > 1 {
				return askAnswer{}, fmt.Errorf("no usable noul for %s", key)
			}
			row = append(row, p)
		}
		out.scores = append(out.scores, row)
	}
	if m, ok := member(v, "model").(string); ok {
		out.model = &m
	}
	if n, ok := asI64(member(member(v, "usage"), "input_tokens")); ok {
		out.tokens = &n
	}
	return out, nil
}

func askOutcome(toolUseID string, questions []AskedQuestion, scores [][]float64) map[string]any {
	qs := make([]map[string]any, 0, len(questions))
	for i, q := range questions {
		sug, ok := Suggest(scores[i])
		var suggested any
		if ok {
			suggested = sug
		}
		qs = append(qs, map[string]any{"index": q.Index, "scores": scores[i], "suggested": suggested})
	}
	return map[string]any{"tool_use_id": toolUseID, "questions": qs}
}

type AskLookup int

const (
	AskNever AskLookup = iota
	AskNoHint
	AskHint
)

type AskPending struct {
	Kind AskLookup
	Hint map[string]any
}

var inFlight sync.Map

func takeFlight(key string) bool {
	_, loaded := inFlight.LoadOrStore(key, struct{}{})
	return !loaded
}

func releaseFlight(key string) {
	inFlight.Delete(key)
}

type PendingQuestion interface {
	QuestionPending(ctx context.Context, bot db.Bot, run db.Run, tool string) bool
}

type AskDeps interface {
	Deps
	KeyReady(ctx context.Context) bool
	PendingQuestion
}

type Spawner interface {
	Go(ctx context.Context, name string, fn func(context.Context))
}

func (s *Service) LookupAsk(ctx context.Context, runID, toolUseID string) (AskPending, error) {
	var rows []struct {
		id, matched string
		errMsg      *string
		model       *string
	}
	if err := s.store.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, "SELECT id, matched_line, error, model FROM judge_shadow WHERE regex_verdict = ? AND run_id = ? ORDER BY at DESC, id DESC", AskVerdict, runID)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var row struct {
				id, matched string
				errMsg      *string
				model       *string
			}
			if err := r.Scan(db.StrictDests(&row.id, &row.matched, &row.errMsg, &row.model)...); err != nil {
				return err
			}
			rows = append(rows, row)
		}
		return r.Err()
	}); err != nil {
		return AskPending{}, err
	}
	for _, row := range rows {
		var v map[string]any
		if err := serdejson.UnmarshalString(row.matched, &v); err != nil {
			continue
		}
		if v["tool_use_id"] != toolUseID {
			continue
		}
		questions, isArr := v["questions"].([]any)
		if row.errMsg != nil || !isArr {
			return AskPending{Kind: AskNoHint}, nil
		}
		hint := map[string]any{
			"ledger_id":       row.id,
			"suggested_by":    SuggestedBy,
			"source_label":    SourceLabel,
			"suggestion_only": true,
			"note":            Badge(nil),
			"model":           row.model,
			"threshold":       SuggestThreshold,
			"margin":          SuggestMargin,
			"questions":       questions,
		}
		return AskPending{Kind: AskHint, Hint: hint}, nil
	}
	return AskPending{Kind: AskNever}, nil
}
