package msgtranslate

import (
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

func ProseStats(text string) (int, int) {
	var prose strings.Builder
	rest := text
	for {
		i := strings.Index(rest, "```")
		if i < 0 {
			break
		}
		prose.WriteString(rest[:i])
		prose.WriteByte(' ')
		if j := strings.Index(rest[i+3:], "```"); j >= 0 {
			rest = rest[i+3+j+3:]
		} else {
			rest = ""
		}
	}
	prose.WriteString(rest)
	latin, cjk := 0, 0
	for _, line := range strings.Split(prose.String(), "\n") {
		for n, tok := range strings.Split(line, "`") {
			if n%2 == 1 {
				continue
			}
			for _, w := range strings.Fields(tok) {
				if strings.HasPrefix(w, "http://") || strings.HasPrefix(w, "https://") {
					continue
				}
				for _, c := range w {
					switch {
					case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
						latin++
					case (c >= 0x3040 && c <= 0x30FF) || (c >= 0x3400 && c <= 0x9FFF) || (c >= 0xAC00 && c <= 0xD7AF):
						cjk++
					}
				}
			}
		}
	}
	return latin, cjk
}
