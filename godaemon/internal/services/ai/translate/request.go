package translate

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
)

type Request struct {
	UseCase   string
	System    *string
	Prompt    string
	MaxTokens uint32
	Format    any
}

func BuildRequest(content string) Request {
	sys := System
	return Request{UseCase: UseCase, System: &sys, Prompt: promptHead + content + promptTail, MaxTokens: MaxOutTokens}
}

func BuildRetryRequest(content, prevReason string) Request {
	req := BuildRequest(content)
	note := retryUnchanged
	switch prevReason {
	case "japanese_output":
		note = retryJapanese
	case "markdown_structure":
		note = retryMarkdown
	}
	req.Prompt = note + "\n" + req.Prompt
	return req
}

func CleanReply(text string) string {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "<source>") && strings.HasSuffix(t, "</source>") && len(t) >= len("<source></source>") {
		return strings.TrimSpace(t[len("<source>") : len(t)-len("</source>")])
	}
	start, end := strings.Index(t, "<source>"), strings.LastIndex(t, "</source>")
	if start >= 0 && end >= 0 && start < end {
		return strings.TrimSpace(t[start+len("<source>") : end])
	}
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(t, "<source>", ""), "</source>", ""))
}

func CacheKey(id, content string) string {
	h := sha256.New()
	h.Write([]byte(PromptVersion))
	h.Write([]byte{0})
	h.Write([]byte(id))
	h.Write([]byte{0})
	h.Write([]byte(content))
	return hex.EncodeToString(h.Sum(nil))
}

func CachePath(dataDir, key string) string {
	return filepath.Join(dataDir, CacheDir, key+".json")
}

func RejectionBody(reason string, translation *string, detail any) map[string]any {
	v := map[string]any{"error": "translate_rejected", "reason": reason}
	if translation != nil && strings.TrimSpace(*translation) != "" {
		v["translation"] = *translation
	}
	if detail != nil {
		v["detail"] = detail
	}
	return v
}
