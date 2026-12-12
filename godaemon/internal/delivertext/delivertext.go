package delivertext

import (
	"slices"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type attachment struct {
	ID   *string `json:"id"`
	Name *string `json:"name"`
	Mime *string `json:"mime"`
	Size *int64  `json:"size"`
	Path *string `json:"path"`
}

type replyQuote struct {
	MessageID *string `json:"message_id"`
	Who       *string `json:"who"`
	When      *string `json:"when"`
	Quote     *string `json:"quote"`
}

func parseAttachments(raw *string) []attachment {
	if raw == nil {
		return nil
	}
	var items []attachment
	if serdejson.UnmarshalString(*raw, &items) != nil {
		return nil
	}
	for _, a := range items {
		if a.ID == nil || a.Name == nil || a.Mime == nil || a.Size == nil || a.Path == nil {
			return nil
		}
	}
	return items
}

func deliverText(text string, items []attachment) string {
	if len(items) == 0 {
		return text
	}
	var s strings.Builder
	if body := strings.TrimRightFunc(text, unicode.IsSpace); body != "" {
		s.WriteString(body)
		s.WriteString("\n\n")
	}
	kind, which := "圖片", "這些"
	for _, a := range items {
		if !strings.HasPrefix(*a.Mime, "image/") {
			kind = "檔案"
		}
	}
	if len(items) == 1 {
		which = "這個"
	}
	s.WriteString("附加" + kind + "（請讀取" + which + "檔案來查看）：\n")
	for _, a := range items {
		s.WriteString(*a.Path)
		s.WriteString("\n")
	}
	return strings.TrimRightFunc(s.String(), unicode.IsSpace)
}

type File struct {
	Mime string
	Path string
}

func Attached(text string, files []File) string {
	items := make([]attachment, len(files))
	for i := range files {
		items[i] = attachment{Mime: &files[i].Mime, Path: &files[i].Path}
	}
	return deliverText(text, items)
}

func compose(text string, raw *string) string {
	var q replyQuote
	if raw == nil || serdejson.UnmarshalString(*raw, &q) != nil || q.MessageID == nil || q.Who == nil || q.When == nil || q.Quote == nil {
		return text
	}
	var quoted []string
	if body := *q.Quote; body != "" {
		for _, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
			line = strings.TrimSuffix(line, "\r")
			if line == "" {
				quoted = append(quoted, ">")
			} else {
				quoted = append(quoted, "> "+line)
			}
		}
	}
	who := "your"
	if *q.Who == "user" {
		who = "my"
	}
	return "Re " + who + " " + *q.When + " msg:\n" + strings.Join(quoted, "\n") + "\n\n" + text
}

func Candidates(content string, attachmentsJSON, replyQuoteJSON *string) []string {
	withFiles := deliverText(content, parseAttachments(attachmentsJSON))
	var out []string
	for _, c := range []string{compose(withFiles, replyQuoteJSON), withFiles} {
		if c != content && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return append(out, content)
}
