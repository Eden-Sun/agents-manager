package msgtranslate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/strictjson"
)

const (
	CacheDir          = "message-translate"
	promptVersion     = "4"
	recordTextMaxRune = 1500
)

type RejectDetail struct {
	Check      string   `json:"check"`
	SrcLatin   int      `json:"src_latin"`
	SrcCJK     int      `json:"src_cjk"`
	ReplyLatin int      `json:"reply_latin"`
	ReplyCJK   int      `json:"reply_cjk"`
	Identical  bool     `json:"identical"`
	Models     []string `json:"models"`
	Attempts   int      `json:"attempts"`
}

type AttemptLog struct {
	Model         string   `json:"model"`
	Effort        *string  `json:"effort,omitempty"`
	Reason        *string  `json:"reason,omitempty"`
	JevProb       *float64 `json:"jev_prob,omitempty"`
	CostUSD       *float64 `json:"cost_usd,omitempty"`
	Text          *string  `json:"text,omitempty"`
	TextTruncated bool     `json:"text_truncated,omitempty"`
	SameAsFinal   bool     `json:"same_as_final,omitempty"`
	HasText       bool     `json:"has_text,omitempty"`
	Checks        any      `json:"checks,omitempty"`
}

type Retro struct {
	At            string       `json:"at"`
	MessageID     string       `json:"message_id"`
	BotID         string       `json:"bot_id"`
	ProjectID     string       `json:"project_id"`
	Note          *string      `json:"note"`
	Model         string       `json:"model"`
	Effort        *string      `json:"effort"`
	PromptVersion string       `json:"prompt_version"`
	CostUSD       *float64     `json:"cost_usd"`
	Attempts      []AttemptLog `json:"attempts"`
	JevProb       *float64     `json:"jev_prob"`
	LowConfidence bool         `json:"low_confidence"`
	LocalChecks   any          `json:"local_checks"`
	Source        string       `json:"source"`
	Translation   string       `json:"translation"`
}

type CacheEntry struct {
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

type Note struct {
	At   string `json:"at"`
	Note string `json:"note"`
}

type Record struct {
	At            string        `json:"at"`
	MessageID     *string       `json:"message_id"`
	BotID         *string       `json:"bot_id"`
	ProjectID     *string       `json:"project_id"`
	Status        string        `json:"status"`
	Model         string        `json:"model"`
	Effort        *string       `json:"effort"`
	PromptVersion string        `json:"prompt_version"`
	CostUSD       *float64      `json:"cost_usd"`
	Attempts      []AttemptLog  `json:"attempts"`
	Retried       bool          `json:"retried"`
	JevProb       *float64      `json:"jev_prob"`
	LowConfidence bool          `json:"low_confidence"`
	LocalChecks   any           `json:"local_checks"`
	CheckFailed   bool          `json:"check_failed"`
	Rejected      *string       `json:"rejected"`
	RejectDetail  *RejectDetail `json:"reject_detail"`
	Source        string        `json:"source"`
	Translation   string        `json:"translation"`
	Notes         []Note        `json:"notes"`
}

type MessageContext struct {
	ID        string
	BotID     string
	ProjectID string
	Content   string
}

func CacheKey(id, content string) string {
	h := sha256.New()
	h.Write([]byte(promptVersion))
	h.Write([]byte{0})
	h.Write([]byte(id))
	h.Write([]byte{0})
	h.Write([]byte(content))
	return hex.EncodeToString(h.Sum(nil))
}

func CachePath(dataDir, key string) string {
	return filepath.Join(dataDir, CacheDir, key+".json")
}

func ParseEntry(raw []byte) (CacheEntry, error) {
	top, err := strictjson.Object(raw, "translation", "model", "prompt_version")
	if err != nil {
		return CacheEntry{}, err
	}
	if rd, ok := top["reject_detail"]; ok && !isNull(rd) {
		if _, err := strictjson.Object(rd, "check", "src_latin", "src_cjk", "reply_latin", "reply_cjk", "identical", "models", "attempts"); err != nil {
			return CacheEntry{}, fmt.Errorf("reject_detail: %w", err)
		}
	}
	if al, ok := top["attempt_log"]; ok && !isNull(al) {
		if err := checkAttempts(al); err != nil {
			return CacheEntry{}, err
		}
	}
	if rs, ok := top["retros"]; ok && !isNull(rs) {
		var retros []json.RawMessage
		if err := json.Unmarshal(rs, &retros); err != nil {
			return CacheEntry{}, err
		}
		for _, r := range retros {
			if _, err := strictjson.Object(r, "at", "message_id", "bot_id", "project_id", "model", "prompt_version", "attempts", "low_confidence", "local_checks", "source", "translation"); err != nil {
				return CacheEntry{}, fmt.Errorf("retros: %w", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(r, &fields); err != nil {
				return CacheEntry{}, err
			}
			if err := checkAttempts(fields["attempts"]); err != nil {
				return CacheEntry{}, fmt.Errorf("retros: %w", err)
			}
		}
	}
	var e CacheEntry
	if err := serdejson.UnmarshalWithOptions(raw, &e, serdejson.UnmarshalOptions{DefaultMissingFields: true}); err != nil {
		return CacheEntry{}, err
	}
	return e, nil
}

func checkAttempts(raw json.RawMessage) error {
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return err
	}
	for _, a := range list {
		if _, err := strictjson.Object(a, "model"); err != nil {
			return fmt.Errorf("attempt: %w", err)
		}
	}
	return nil
}

func isNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

func LoadEntry(path string) (CacheEntry, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return CacheEntry{}, false
	}
	e, err := ParseEntry(raw)
	if err != nil {
		return CacheEntry{}, false
	}
	return e, true
}

func fileMtime(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	return info.ModTime().UTC().Format("2006-01-02T15:04:05.000Z"), true
}

func truncRunes(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func asNonEmptyObject(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok && len(m) > 0
}

func flagsFailed(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for _, x := range m {
		if b, ok := x.(bool); ok && b {
			return true
		}
	}
	return false
}

func RecordFromEntry(e CacheEntry, path string, ctx *MessageContext) (Record, bool) {
	hasDone := strings.TrimSpace(e.Translation) != ""
	if !hasDone && e.Rejected == nil {
		return Record{}, false
	}
	var lastRetro *Retro
	if n := len(e.Retros); n > 0 {
		lastRetro = &e.Retros[n-1]
	}
	var (
		messageID, botID, projectID *string
		fullSource                  *string
	)
	if ctx != nil {
		messageID, botID, projectID = &ctx.ID, &ctx.BotID, &ctx.ProjectID
		fullSource = &ctx.Content
	} else {
		messageID, botID, projectID = e.MessageID, e.BotID, e.ProjectID
	}
	if ctx == nil && lastRetro != nil {
		if messageID == nil && lastRetro.MessageID != "" {
			messageID = &lastRetro.MessageID
		}
		if botID == nil && lastRetro.BotID != "" {
			botID = &lastRetro.BotID
		}
		if projectID == nil && lastRetro.ProjectID != "" {
			projectID = &lastRetro.ProjectID
		}
	}

	var source string
	switch {
	case fullSource != nil:
		source = truncRunes(*fullSource, recordTextMaxRune)
	case e.SourceHead != nil:
		source = *e.SourceHead
	case lastRetro != nil:
		source = lastRetro.Source
	}

	fullTranslation := e.Translation
	if !hasDone {
		if e.RejectedTranslation != nil {
			fullTranslation = *e.RejectedTranslation
		} else {
			fullTranslation = ""
		}
	}
	translation := truncRunes(fullTranslation, recordTextMaxRune)

	raw := e.AttemptLog
	if len(raw) == 0 && lastRetro != nil {
		raw = lastRetro.Attempts
	}
	attempts := make([]AttemptLog, 0, len(raw))
	for _, a := range raw {
		a.HasText = a.Text != nil
		attempts = append(attempts, a)
	}

	model := e.Model
	if model == "" {
		model = modelFallback(attempts, e.RejectDetail, lastRetro)
	}

	retried := len(attempts) > 1 || (e.RejectDetail != nil && e.RejectDetail.Attempts > 1)

	var localChecks any
	switch {
	case fullSource != nil && fullTranslation != "":
		localChecks = localCheckFlags(*fullSource, fullTranslation)
	case source != "" && translation != "":
		localChecks = localCheckFlags(source, translation)
	case lastRetro != nil:
		if m, ok := asNonEmptyObject(lastRetro.LocalChecks); ok {
			localChecks = m
		}
	}
	checkFailed := flagsFailed(localChecks) || e.LowConfidence || e.Rejected != nil

	at := ""
	switch {
	case e.TranslatedAt != nil:
		at = *e.TranslatedAt
	case e.RejectedAt != nil:
		at = *e.RejectedAt
	case lastRetro != nil:
		at = lastRetro.At
	default:
		if m, ok := fileMtime(path); ok {
			at = m
		}
	}

	notes := make([]Note, 0, len(e.Retros))
	for _, r := range e.Retros {
		if r.Note != nil {
			notes = append(notes, Note{At: r.At, Note: *r.Note})
		}
	}

	status := "rejected"
	if hasDone {
		status = "done"
	}
	return Record{
		At:            at,
		MessageID:     messageID,
		BotID:         botID,
		ProjectID:     projectID,
		Status:        status,
		Model:         model,
		Effort:        e.Effort,
		PromptVersion: e.PromptVersion,
		CostUSD:       e.CostUSD,
		Attempts:      attempts,
		Retried:       retried,
		JevProb:       e.JevProb,
		LowConfidence: e.LowConfidence,
		LocalChecks:   localChecks,
		CheckFailed:   checkFailed,
		Rejected:      e.Rejected,
		RejectDetail:  e.RejectDetail,
		Source:        source,
		Translation:   translation,
		Notes:         notes,
	}, true
}

func modelFallback(attempts []AttemptLog, detail *RejectDetail, lastRetro *Retro) string {
	if len(attempts) > 0 {
		return attempts[len(attempts)-1].Model
	}
	if detail != nil && len(detail.Models) > 0 {
		return detail.Models[len(detail.Models)-1]
	}
	if lastRetro != nil {
		return lastRetro.Model
	}
	return ""
}

func CollectRecords(dir string) []Record {
	out := []Record{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, f := range entries {
		name := f.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, "pq-") {
			continue
		}
		path := filepath.Join(dir, name)
		e, ok := LoadEntry(path)
		if !ok {
			continue
		}
		if rec, ok := RecordFromEntry(e, path, nil); ok {
			out = append(out, rec)
		}
	}
	return out
}
