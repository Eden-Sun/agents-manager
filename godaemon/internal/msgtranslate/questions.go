package msgtranslate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

const (
	pqCachePrefix   = "pq-"
	pqPromptVersion = "1"
	PQMaxChars      = 12000
	PQMaxQuestions  = 8
	pqMaxOutTokens  = 6000
	pqSystem        = "You are a translation engine. The user message is a JSON questionnaire that an AI coding agent asks its operator. " +
		"Translate every \"header\", \"question\", option \"label\" and option \"description\" into Traditional Chinese (zh-TW, Taiwan usage). " +
		"Keep every \"id\" exactly as given, and keep the same questions and options in the same order. " +
		"Do NOT translate code, identifiers, file paths, commands, URLs, environment variables, branch names, commit hashes or issue numbers: copy them verbatim. " +
		"Empty strings stay empty. Do not add explanations. Reply with JSON only, matching the schema."
)

type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

type Question struct {
	Header   string           `json:"header"`
	Question string           `json:"question"`
	Options  []QuestionOption `json:"options"`
}

type pqCacheEntry struct {
	Questions     any      `json:"questions"`
	Model         string   `json:"model"`
	PromptVersion string   `json:"prompt_version"`
	CostUSD       *float64 `json:"cost_usd,omitempty"`
}

func pqQID(qi int) string     { return fmt.Sprintf("q%d", qi) }
func pqOID(qi, oi int) string { return fmt.Sprintf("q%d-o%d", qi, oi) }

func pqOutputSchema() map[string]any {
	str := map[string]any{"type": "string"}
	option := map[string]any{
		"type": "object", "additionalProperties": false, "required": []any{"id", "label", "description"},
		"properties": map[string]any{"id": str, "label": str, "description": str},
	}
	return map[string]any{
		"type": "object", "additionalProperties": false, "required": []any{"questions"},
		"properties": map[string]any{"questions": map[string]any{"type": "array", "items": map[string]any{
			"type": "object", "additionalProperties": false, "required": []any{"id", "header", "question", "options"},
			"properties": map[string]any{"id": str, "header": str, "question": str, "options": map[string]any{"type": "array", "items": option}},
		}}},
	}
}

func pqPayload(qs []Question) map[string]any {
	questions := make([]any, 0, len(qs))
	for qi, q := range qs {
		options := make([]any, 0, len(q.Options))
		for oi, o := range q.Options {
			options = append(options, map[string]any{"id": pqOID(qi, oi), "label": o.Label, "description": o.Description})
		}
		questions = append(questions, map[string]any{"id": pqQID(qi), "header": q.Header, "question": q.Question, "options": options})
	}
	return map[string]any{"questions": questions}
}

func pqChars(qs []Question) int {
	n := 0
	for _, q := range qs {
		n += len([]rune(q.Header)) + len([]rune(q.Question))
		for _, o := range q.Options {
			n += len([]rune(o.Label)) + len([]rune(o.Description))
		}
	}
	return n
}

func pqStr(o map[string]any, key, orig string) (string, error) {
	raw, ok := o[key].(string)
	if !ok {
		return "", fmt.Errorf("missing %s", key)
	}
	s := strings.TrimSpace(raw)
	if s == "" && strings.TrimSpace(orig) != "" {
		return "", fmt.Errorf("empty %s", key)
	}
	return s, nil
}

func pqCheck(text string, qs []Question) ([]any, error) {
	var v any
	if err := serdejson.Unmarshal([]byte(text), &v); err != nil {
		return nil, fmt.Errorf("bad_json: %w", err)
	}
	top, _ := v.(map[string]any)
	out, ok := top["questions"].([]any)
	if !ok {
		return nil, fmt.Errorf("missing questions")
	}
	if len(out) != len(qs) {
		return nil, fmt.Errorf("question count mismatch")
	}
	res := make([]any, 0, len(qs))
	for qi, q := range qs {
		o, _ := out[qi].(map[string]any)
		if o["id"] != pqQID(qi) {
			return nil, fmt.Errorf("question id mismatch")
		}
		header, err := pqStr(o, "header", q.Header)
		if err != nil {
			return nil, err
		}
		question, err := pqStr(o, "question", q.Question)
		if err != nil {
			return nil, err
		}
		optsOut, ok := o["options"].([]any)
		if !ok {
			return nil, fmt.Errorf("missing options")
		}
		if len(optsOut) != len(q.Options) {
			return nil, fmt.Errorf("option count mismatch")
		}
		opts := make([]any, 0, len(q.Options))
		for oi, po := range q.Options {
			oo, _ := optsOut[oi].(map[string]any)
			if oo["id"] != pqOID(qi, oi) {
				return nil, fmt.Errorf("option id mismatch")
			}
			label, err := pqStr(oo, "label", po.Label)
			if err != nil {
				return nil, err
			}
			description, err := pqStr(oo, "description", po.Description)
			if err != nil {
				return nil, err
			}
			opts = append(opts, map[string]any{"id": pqOID(qi, oi), "label": label, "description": description})
		}
		res = append(res, map[string]any{"id": pqQID(qi), "header": header, "question": question, "options": opts})
	}
	return res, nil
}

func (s *Service) loadPQ(ctx context.Context, path string) (map[string]any, bool) {
	raw, err := s.Files.ReadFile(ctx, path, cacheReadCap)
	if err != nil {
		return nil, false
	}
	var v any
	if serdejson.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	e, _ := v.(map[string]any)
	questions, isArray := e["questions"].([]any)
	model, hasModel := e["model"].(string)
	if !isArray || !hasModel || e["prompt_version"] != pqPromptVersion {
		return nil, false
	}
	return map[string]any{"questions": questions, "model": model, "cached": true, "cost_usd": e["cost_usd"]}, true
}

func pqCachePath(dataDir string, payload string) string {
	h := sha256.New()
	h.Write([]byte(pqPromptVersion))
	h.Write([]byte{0})
	h.Write([]byte(payload))
	return filepath.Join(dataDir, CacheDir, pqCachePrefix+hex.EncodeToString(h.Sum(nil))+".json")
}

func (s *Service) TranslateQuestions(ctx context.Context, qs []Question) (map[string]any, *apierr.Error) {
	payload, err := serdejson.MarshalSortedString(pqPayload(qs))
	if err != nil {
		return nil, apierr.Upstream(err)
	}
	path := pqCachePath(s.DataDir, payload)
	if hit, ok := s.loadPQ(ctx, path); ok {
		return hit, nil
	}
	leave, waitErr := s.enter(ctx, path)
	if waitErr != nil {
		return nil, apierr.Upstream(waitErr)
	}
	defer leave()
	if hit, ok := s.loadPQ(ctx, path); ok {
		return hit, nil
	}
	sys := pqSystem
	reply, callErr := s.API.Complete(ctx, claudeapi.UseRequest{UseCase: UseCase, System: &sys, Prompt: payload, MaxTokens: pqMaxOutTokens, Format: pqOutputSchema()}, claudeapi.Options{})
	if callErr != nil {
		return nil, errorOf(callErr)
	}
	questions, checkErr := pqCheck(reply.Text, qs)
	if checkErr != nil {
		return nil, upstream("translate_failed: %s", checkErr.Error())
	}
	persist, stop := claudeapi.PersistContext(ctx)
	defer stop()
	cost := costUSD(reply.Model, reply.Usage)
	raw, err := serdejson.Marshal(pqCacheEntry{Questions: questions, Model: reply.Model, PromptVersion: pqPromptVersion, CostUSD: cost})
	if err == nil {
		if err = s.Files.MkdirAll(persist, filepath.Dir(path), 0o755); err == nil {
			err = s.Files.WriteFileAtomic(persist, path, raw, 0o600)
		}
	}
	if err != nil {
		slog.Warn("pending question translate cache write failed", "error", err)
	}
	body := map[string]any{"questions": questions, "model": reply.Model, "cached": false, "cost_usd": floatOrNil(cost)}
	if reply.Usage != nil {
		body["usage"] = usageJSON(reply.Usage)
	}
	return body, nil
}

func (s *Service) PostPendingQuestionTranslate(ctx context.Context, user bool, qs []Question) (map[string]any, *apierr.Error) {
	if !user {
		return nil, userOnly()
	}
	if len(qs) == 0 || len(qs) > PQMaxQuestions {
		return nil, bad(fmt.Sprintf("questions must be 1..=%d", PQMaxQuestions))
	}
	chars := pqChars(qs)
	if chars == 0 {
		return nil, bad("empty questionnaire")
	}
	if chars > PQMaxChars {
		return nil, &apierr.Error{Status: http.StatusUnprocessableEntity, Body: map[string]any{"error": "questionnaire_too_long", "max_chars": PQMaxChars}}
	}
	return s.TranslateQuestions(ctx, qs)
}
