package msgtranslate

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

type wireEntry struct {
	Translation         string        `json:"translation"`
	Model               string        `json:"model"`
	PromptVersion       string        `json:"prompt_version"`
	CostUSD             *float64      `json:"cost_usd,omitempty"`
	JevProb             *float64      `json:"jev_prob,omitempty"`
	LowConfidence       bool          `json:"low_confidence,omitempty"`
	Rejected            *string       `json:"rejected,omitempty"`
	RejectedAt          *string       `json:"rejected_at,omitempty"`
	RejectedTranslation *string       `json:"rejected_translation,omitempty"`
	RejectDetail        *RejectDetail `json:"reject_detail,omitempty"`
	ReportSentAt        *string       `json:"report_sent_at,omitempty"`
	Effort              *string       `json:"effort,omitempty"`
	AttemptLog          []AttemptLog  `json:"attempt_log,omitempty"`
	Retros              []Retro       `json:"retros,omitempty"`
	MessageID           *string       `json:"message_id,omitempty"`
	BotID               *string       `json:"bot_id,omitempty"`
	ProjectID           *string       `json:"project_id,omitempty"`
	SourceHead          *string       `json:"source_head,omitempty"`
	TranslatedAt        *string       `json:"translated_at,omitempty"`
}

func LoadHit(path string) (CacheEntry, bool) {
	e, ok := LoadEntry(path)
	if !ok || strings.TrimSpace(e.Translation) == "" || isMostlyEnglishReply(e.Translation) {
		return CacheEntry{}, false
	}
	if hasJapaneseKana(e.Translation) && (e.SourceHead == nil || !hasJapaneseKana(*e.SourceHead)) {
		return CacheEntry{}, false
	}
	return e, true
}

func LoadRejection(path string) (string, *string, bool) {
	e, ok := LoadEntry(path)
	if !ok || e.Rejected == nil || *e.Rejected == "low_fidelity" || strings.TrimSpace(e.Translation) != "" {
		return "", nil, false
	}
	return *e.Rejected, e.RejectedTranslation, true
}

func LoadRejectionDetail(path string) *RejectDetail {
	e, ok := LoadEntry(path)
	if !ok {
		return nil
	}
	return e.RejectDetail
}

func HitBody(hit CacheEntry) map[string]any {
	return map[string]any{
		"translation":    hit.Translation,
		"model":          hit.Model,
		"cached":         true,
		"cost_usd":       hit.CostUSD,
		"low_confidence": hit.LowConfidence,
		"jev_prob":       hit.JevProb,
	}
}

func Save(ctx context.Context, path string, entry CacheEntry) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if len(entry.Retros) == 0 {
		if prev, ok := LoadEntry(path); ok {
			entry.Retros = prev.Retros
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(wireEntry(entry)); err != nil {
		return err
	}
	return localfs.New().WriteFileAtomic(ctx, path, bytes.TrimSuffix(buf.Bytes(), []byte("\n")), 0o600)
}
