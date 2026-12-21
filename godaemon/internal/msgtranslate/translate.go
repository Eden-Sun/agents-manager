package msgtranslate

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate/zhconvert"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

const (
	redoCooldown       = 60 * time.Second
	retryFallbackModel = "claude-sonnet-5-5"
	cacheReadCap       = 16 << 20
	messageMetaSQL     = "SELECT c.bot_id, b.project_id FROM messages m JOIN conversations c ON c.id = m.conversation_id JOIN bots b ON b.id = c.bot_id WHERE m.id = ?"
	messageRowSQL      = "SELECT role, content FROM messages WHERE id = ?"
)

type Completer interface {
	Complete(ctx context.Context, req claudeapi.UseRequest, opt claudeapi.Options) (claudeapi.Reply, *claudeapi.Error)
}

type UseInfo struct {
	Effort     string
	Provider   string
	RetryModel string
}

type ZHConverter interface {
	LocalApplies(text string) bool
	ToTraditional(text string) string
	Model() string
}

type Service struct {
	API     Completer
	Auto    func(ctx context.Context) bool
	Use     func(ctx context.Context) UseInfo
	MinProb func(ctx context.Context) float64
	Jev     func(ctx context.Context, messageID, source, translation string) *float64
	ZH      ZHConverter
	Inbox   func(ctx context.Context, eventKey, managerID string, payload map[string]any) error
	Store   *db.CoreStore
	Files   ports.LocalFS
	Clock   ports.Clock
	DataDir string

	mu      sync.Mutex
	flights map[string]*flight
}

type flight struct {
	turn chan struct{}
	refs int
}

func (s *Service) enter(ctx context.Context, path string) (func(), error) {
	s.mu.Lock()
	if s.flights == nil {
		s.flights = map[string]*flight{}
	}
	f := s.flights[path]
	if f == nil {
		f = &flight{turn: make(chan struct{}, 1)}
		s.flights[path] = f
	}
	f.refs++
	s.mu.Unlock()
	leave := func(held bool) {
		if held {
			<-f.turn
		}
		s.mu.Lock()
		if f.refs--; f.refs == 0 {
			delete(s.flights, path)
		}
		s.mu.Unlock()
	}
	select {
	case f.turn <- struct{}{}:
		return func() { leave(true) }, nil
	case <-ctx.Done():
		leave(false)
		return nil, ctx.Err()
	}
}

func (s *Service) readEntry(ctx context.Context, path string) (CacheEntry, bool) {
	raw, err := s.Files.ReadFile(ctx, path, cacheReadCap)
	if err != nil {
		return CacheEntry{}, false
	}
	e, err := ParseEntry(raw)
	return e, err == nil
}

func (s *Service) load(ctx context.Context, path string) (CacheEntry, bool) {
	e, ok := s.readEntry(ctx, path)
	if !ok || strings.TrimSpace(e.Translation) == "" || isMostlyEnglishReply(e.Translation) {
		return CacheEntry{}, false
	}
	if hasJapaneseKana(e.Translation) && (e.SourceHead == nil || !hasJapaneseKana(*e.SourceHead)) {
		return CacheEntry{}, false
	}
	return e, true
}

func (s *Service) loadRejection(ctx context.Context, path string) (CacheEntry, bool) {
	e, ok := s.readEntry(ctx, path)
	if !ok || e.Rejected == nil || *e.Rejected == "low_fidelity" || strings.TrimSpace(e.Translation) != "" {
		return CacheEntry{}, false
	}
	return e, true
}

func (s *Service) hitFor(ctx context.Context, path string, redo bool) (CacheEntry, bool) {
	hit, ok := s.load(ctx, path)
	if !ok || !redo {
		return hit, ok
	}
	st, err := s.Files.Stat(ctx, path)
	if err != nil {
		return CacheEntry{}, false
	}
	age := s.Clock.Now().Sub(st.ModTime())
	return hit, age >= 0 && age < redoCooldown
}

func (s *Service) save(ctx context.Context, path string, entry CacheEntry) error {
	if err := s.Files.MkdirAll(ctx, filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if len(entry.Retros) == 0 {
		if old, ok := s.readEntry(ctx, path); ok {
			entry.Retros = old.Retros
		}
	}
	raw, err := serdejson.Marshal(entry)
	if err != nil {
		return err
	}
	return s.Files.WriteFileAtomic(ctx, path, raw, 0o600)
}

func hitBody(hit CacheEntry) map[string]any {
	return map[string]any{
		"translation": traditional(hit.Translation), "model": hit.Model, "cached": true,
		"cost_usd": floatOrNil(hit.CostUSD), "low_confidence": hit.LowConfidence, "jev_prob": floatOrNil(hit.JevProb),
	}
}

func traditional(text string) string {
	if zhconvert.IsMostlySimplified(text) {
		return zhconvert.ToTraditional(text)
	}
	return text
}

func floatOrNil(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func intOrNil(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func usageJSON(u *claudeapi.Usage) map[string]any {
	return map[string]any{
		"input_tokens": intOrNil(u.InputTokens), "output_tokens": intOrNil(u.OutputTokens),
		"cache_creation_input_tokens": intOrNil(u.CacheCreationInputTokens), "cache_read_input_tokens": intOrNil(u.CacheReadInputTokens),
	}
}

func rejectionError(reason string, translation *string, detail *RejectDetail) *apierr.Error {
	body := map[string]any{"error": "translate_rejected", "reason": reason}
	if translation != nil && strings.TrimSpace(*translation) != "" {
		body["translation"] = traditional(*translation)
	}
	if detail != nil {
		body["detail"] = *detail
	}
	return &apierr.Error{Status: http.StatusUnprocessableEntity, Body: body}
}

func IsQualityRejection(e *apierr.Error) bool {
	return e != nil && e.Status == http.StatusUnprocessableEntity && e.Body["error"] == "translate_rejected"
}

func conflict(reason string, extra map[string]any) *apierr.Error {
	body := map[string]any{"error": "conflict", "reason": reason}
	for k, v := range extra {
		body[k] = v
	}
	return &apierr.Error{Status: http.StatusConflict, Body: body}
}

func bad(message string) *apierr.Error {
	return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "message": message}}
}

func userOnly() *apierr.Error {
	return &apierr.Error{Status: http.StatusForbidden, Body: map[string]any{"error": "forbidden", "reason": "user_only"}}
}

func upstream(format string, args ...any) *apierr.Error {
	return apierr.Upstream(fmt.Errorf(format, args...))
}

func errorOf(e *claudeapi.Error) *apierr.Error {
	switch e.Kind {
	case claudeapi.KindDisabled, claudeapi.KindNoKey:
		return conflict("claude_api_not_configured", map[string]any{"message": e.Error()})
	case claudeapi.KindOpenAINotConfigured:
		return conflict("openai_not_configured", map[string]any{"message": "OpenAI 未啟用或未設定金鑰", "detail": e.Error()})
	case claudeapi.KindGeminiNotConfigured:
		return conflict("gemini_not_configured", map[string]any{"message": "Gemini 未啟用或未設定金鑰", "detail": e.Error()})
	case claudeapi.KindBudget, claudeapi.KindAuth, claudeapi.KindRateLimited, claudeapi.KindServer, claudeapi.KindTimeout, claudeapi.KindNetwork,
		claudeapi.KindRejected, claudeapi.KindBadResponse, claudeapi.KindBadConfig, claudeapi.KindCancelled, claudeapi.KindNoCredits:
	}
	return upstream("translate_failed: %s", e.Error())
}

func (s *Service) messageMeta(ctx context.Context, id string) (bot, project *string) {
	_ = s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, messageMetaSQL, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		var b, p string
		if rows.Next() && rows.Scan(db.StrictDests(&b, &p)...) == nil {
			bot, project = &b, &p
		}
		return rows.Err()
	})
	return bot, project
}

func (s *Service) Translate(ctx context.Context, id, content string) (map[string]any, *apierr.Error) {
	return s.core(ctx, id, content, false, false)
}

func (s *Service) TranslateWith(ctx context.Context, id, content string, force bool) (map[string]any, *apierr.Error) {
	return s.core(ctx, id, content, force, false)
}

func (s *Service) TranslateRedo(ctx context.Context, id, content string) (map[string]any, *apierr.Error) {
	return s.core(ctx, id, content, true, true)
}

func (s *Service) settled(ctx context.Context, path string, force, redo bool) (map[string]any, *apierr.Error, bool) {
	if hit, ok := s.hitFor(ctx, path, redo); ok {
		return hitBody(hit), nil, true
	}
	if !force {
		if e, ok := s.loadRejection(ctx, path); ok {
			return nil, rejectionError(*e.Rejected, e.RejectedTranslation, e.RejectDetail), true
		}
	}
	return nil, nil, false
}

func (s *Service) core(ctx context.Context, id, content string, force, redo bool) (map[string]any, *apierr.Error) {
	path := CachePath(s.DataDir, CacheKey(id, content))
	if hit, ok := s.hitFor(ctx, path, redo); ok {
		return hitBody(hit), nil
	}
	if s.ZH != nil && s.ZH.LocalApplies(content) {
		bot, project := s.messageMeta(ctx, id)
		return s.localConvert(ctx, id, bot, project, content, path), nil
	}
	if out, err, done := s.settled(ctx, path, force, redo); done {
		return out, err
	}
	leave, waitErr := s.enter(ctx, path)
	if waitErr != nil {
		return nil, apierr.Upstream(waitErr)
	}
	defer leave()
	if out, err, done := s.settled(ctx, path, force, redo); done {
		return out, err
	}
	return s.upstream(ctx, id, content, path, force)
}

func (s *Service) localConvert(ctx context.Context, id string, bot, project *string, content, path string) map[string]any {
	translation, model, zero, head, now := s.ZH.ToTraditional(content), s.ZH.Model(), 0.0, truncRunes(content, recordTextMaxRune), db.Now()
	entry := CacheEntry{
		Translation: translation, Model: model, PromptVersion: promptVersion, CostUSD: &zero,
		AttemptLog: []AttemptLog{{Model: model, CostUSD: &zero, SameAsFinal: true}},
		MessageID:  &id, BotID: bot, ProjectID: project, SourceHead: &head, TranslatedAt: &now,
	}
	if err := s.save(ctx, path, entry); err != nil {
		slog.Warn("message translate cache write failed", "error", err)
	}
	return map[string]any{"translation": translation, "model": model, "cached": false, "cost_usd": 0.0}
}

type attempt struct {
	translation string
	model       string
	usage       *claudeapi.Usage
	cost        *float64
	effort      *string
	reason      string
	jev         *float64
}

func costUSD(model string, u *claudeapi.Usage) *float64 {
	if u == nil {
		return nil
	}
	micro, ok := claudeapi.CostMicroUSD(model, *u)
	if !ok {
		return nil
	}
	usd := float64(micro) / 1e6
	return &usd
}

func strOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (s *Service) attempt(ctx context.Context, id, content, effort, prevReason, model string) (attempt, *claudeapi.Error) {
	req := BuildRequest(content)
	if prevReason != "" {
		req = BuildRetryRequest(content, prevReason)
	}
	reply, err := s.API.Complete(ctx, req, claudeapi.Options{Model: model, Effort: effort})
	if err != nil {
		return attempt{}, err
	}
	translation := RepairMarkdownTables(CleanReply(reply.Text))
	a := attempt{translation: translation, model: reply.Model, usage: reply.Usage, cost: costUSD(reply.Model, reply.Usage), effort: strOrNil(effort), reason: LocalReason(content, translation)}
	if a.reason == "" && s.Jev != nil {
		a.jev = s.Jev(ctx, id, content, translation)
	}
	return a, nil
}

func (s *Service) attemptUpgraded(ctx context.Context, id, content, prevReason, model string) (attempt, *claudeapi.Error) {
	a, err := s.attempt(ctx, id, content, "", prevReason, model)
	if err == nil || ctx.Err() != nil || model == retryFallbackModel || !fallsBack(err.Kind, model) {
		return a, err
	}
	slog.Warn("translate retry model failed; retrying once with the default model", "model", model, "fallback", retryFallbackModel, "kind", string(err.Kind), "status", err.Status)
	return s.attempt(ctx, id, content, "", prevReason, retryFallbackModel)
}

func fallsBack(kind claudeapi.Kind, model string) bool {
	switch kind {
	case claudeapi.KindOpenAINotConfigured, claudeapi.KindGeminiNotConfigured, claudeapi.KindRejected, claudeapi.KindAuth, claudeapi.KindRateLimited,
		claudeapi.KindServer, claudeapi.KindTimeout, claudeapi.KindNetwork, claudeapi.KindBadConfig:
		return true
	case claudeapi.KindNoCredits:
		return claudeapi.ProviderOfModel(retryFallbackModel) != claudeapi.ProviderOfModel(model)
	case claudeapi.KindDisabled, claudeapi.KindNoKey, claudeapi.KindBudget, claudeapi.KindBadResponse, claudeapi.KindCancelled:
		return false
	}
	return false
}

func needsRetry(a attempt, minProb float64) bool {
	return a.reason != "" || (a.jev != nil && *a.jev < minProb)
}

func score(p *float64) float64 {
	if p == nil {
		return 1
	}
	return *p
}

func totalLess(a, b float64) bool {
	if a != a || b != b {
		return b != b && a == a
	}
	return a < b
}

func attemptLogs(attempts []attempt, final int, content string) []AttemptLog {
	out := make([]AttemptLog, 0, len(attempts))
	for i, a := range attempts {
		log := AttemptLog{Model: a.model, Effort: a.effort, Reason: strOrNil(a.reason), JevProb: a.jev, CostUSD: a.cost, SameAsFinal: i == final, Checks: localCheckFlags(content, a.translation)}
		if i != final {
			text := truncRunes(a.translation, recordTextMaxRune)
			log.Text, log.TextTruncated = &text, text != a.translation
		}
		out = append(out, log)
	}
	return out
}

func (s *Service) markRejected(ctx context.Context, path, reason, source, reply string, models []string, logs []AttemptLog, id, bot, project *string) *apierr.Error {
	sl, sc := ProseStats(source)
	rl, rc := ProseStats(reply)
	identical := strings.TrimSpace(reply) == strings.TrimSpace(source)
	detail := RejectDetail{Check: reason, SrcLatin: sl, SrcCJK: sc, ReplyLatin: rl, ReplyCJK: rc, Identical: identical, Models: models, Attempts: len(models)}
	now, head := db.Now(), truncRunes(source, recordTextMaxRune)
	entry := CacheEntry{
		PromptVersion: promptVersion, Rejected: &reason, RejectedAt: &now, RejectDetail: &detail, AttemptLog: logs,
		MessageID: id, BotID: bot, ProjectID: project, SourceHead: &head, TranslatedAt: &now,
	}
	if strings.TrimSpace(reply) != "" {
		entry.RejectedTranslation = &reply
	}
	slog.Info("message translate rejected by quality check", "check", reason, "src_latin", sl, "src_cjk", sc, "reply_latin", rl, "reply_cjk", rc,
		"identical", identical, "src_chars", len([]rune(source)), "reply_chars", len([]rune(reply)))
	if _, ok := s.load(ctx, path); !ok {
		if err := s.save(ctx, path, entry); err != nil {
			slog.Warn("message translate rejection marker write failed", "error", err)
		}
	}
	return rejectionError(reason, &reply, &detail)
}

func upgradable(reason string) bool {
	switch reason {
	case "untranslated", "partially_untranslated", "japanese_output", "markdown_structure":
		return true
	}
	return false
}

func (s *Service) upstream(ctx context.Context, id, content, path string, force bool) (map[string]any, *apierr.Error) {
	minProb, use := s.MinProb(ctx), s.Use(ctx)
	retryModel := strings.TrimSpace(use.RetryModel)
	var first attempt
	var err *claudeapi.Error
	if force && retryModel != "" {
		first, err = s.attemptUpgraded(ctx, id, content, "", retryModel)
	} else {
		first, err = s.attempt(ctx, id, content, "", "", "")
	}
	if err != nil {
		return nil, errorOf(err)
	}
	attempts := []attempt{first}
	if needsRetry(first, minProb) && ctx.Err() == nil {
		var next attempt
		if retryModel != "" && upgradable(first.reason) && first.model != retryModel {
			next, err = s.attemptUpgraded(ctx, id, content, first.reason, retryModel)
		} else {
			next, err = s.attempt(ctx, id, content, NextEffortFor(use.Provider, use.Effort), first.reason, "")
		}
		if err != nil {
			return nil, errorOf(err)
		}
		attempts = append(attempts, next)
	}
	persist, stop := claudeapi.PersistContext(ctx)
	defer stop()
	bot, project := s.messageMeta(persist, id)
	best := -1
	for i, a := range attempts {
		if a.reason == "" && (best < 0 || !totalLess(score(a.jev), score(attempts[best].jev))) {
			best = i
		}
	}
	logs := attemptLogs(attempts, best, content)
	if best < 0 {
		if ctx.Err() != nil {
			return nil, upstream("translation canceled before the reply was checked")
		}
		last := attempts[len(attempts)-1]
		models := make([]string, len(attempts))
		for i, a := range attempts {
			models[i] = a.model
		}
		return nil, s.markRejected(persist, path, last.reason, content, last.translation, models, logs, &id, bot, project)
	}
	var cost *float64
	for _, a := range attempts {
		if a.cost != nil {
			if cost == nil {
				cost = new(float64)
			}
			*cost += *a.cost
		}
	}
	b := attempts[best]
	b.translation = traditional(b.translation)
	low := b.jev != nil && *b.jev < minProb
	now, head := db.Now(), truncRunes(content, recordTextMaxRune)
	entry := CacheEntry{
		Translation: b.translation, Model: b.model, PromptVersion: promptVersion, CostUSD: cost, JevProb: b.jev, LowConfidence: low, Effort: b.effort,
		AttemptLog: logs, MessageID: &id, BotID: bot, ProjectID: project, SourceHead: &head, TranslatedAt: &now,
	}
	if err := s.save(persist, path, entry); err != nil {
		slog.Warn("message translate cache write failed", "error", err)
	}
	body := map[string]any{"translation": b.translation, "model": b.model, "cached": false, "cost_usd": floatOrNil(cost), "low_confidence": low, "jev_prob": floatOrNil(b.jev)}
	if b.effort != nil {
		body["effort"] = *b.effort
	}
	if b.usage != nil {
		body["usage"] = usageJSON(b.usage)
	}
	return body, nil
}

func (s *Service) PostTranslate(ctx context.Context, user bool, id string, force, retranslate bool) (map[string]any, *apierr.Error) {
	if !user {
		return nil, userOnly()
	}
	var role, content string
	found := false
	if err := s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, messageRowSQL, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&role, &content)...); err != nil {
				return err
			}
			found = true
		}
		return rows.Err()
	}); err != nil {
		return nil, apierr.Upstream(err)
	}
	switch {
	case !found:
		return nil, &apierr.Error{Status: http.StatusNotFound, Body: map[string]any{"error": "not_found", "what": "message"}}
	case role != "assistant":
		return nil, bad("only assistant messages can be translated")
	case strings.TrimSpace(content) == "":
		return nil, bad("empty message")
	case len([]rune(content)) > MaxChars:
		return nil, &apierr.Error{Status: http.StatusUnprocessableEntity, Body: map[string]any{"error": "message_too_long", "max_chars": MaxChars}}
	case retranslate:
		return s.TranslateRedo(ctx, id, content)
	}
	return s.TranslateWith(ctx, id, content, force)
}
