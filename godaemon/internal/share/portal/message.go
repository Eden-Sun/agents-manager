package portal

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func isRustWhitespace(r rune) bool { return unicode.Is(unicode.White_Space, r) }

func trimRust(s string) string { return strings.TrimFunc(s, isRustWhitespace) }

func isControl(r rune) bool { return unicode.Is(unicode.Cc, r) }

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	for i, p := range parts {
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	return parts
}

func isASCIIAlnum(r rune) bool {
	return r < utf8.RuneSelf && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
}

func displayName(stored string) string {
	id, rest, ok := strings.Cut(stored, "-")
	if !ok || len(id) != 26 || rest == "" {
		return stored
	}
	for _, r := range id {
		if !isASCIIAlnum(r) {
			return stored
		}
	}
	return rest
}

func SplitAttachments(content string) (string, []string) {
	text, list, ok := strings.Cut(content, "\n\n"+AttachMark+"\n")
	if !ok {
		return content, []string{}
	}
	names := []string{}
	for _, l := range rustLines(list) {
		if n, ok := strings.CutPrefix(l, "- inbox/"); ok {
			names = append(names, displayName(n))
		}
	}
	return text, names
}

func ShownToShare(role string, relayFrom, rewoundAt *string) bool {
	return rewoundAt == nil && role == "user" && relayFrom != nil && *relayFrom == ShareSender
}

func stripInternalMarks(text string) string {
	tag := strings.TrimRightFunc(SharePrefix, isRustWhitespace)
	if !strings.Contains(text, tag) && !strings.Contains(text, AttachMark) {
		return text
	}
	text = strings.ReplaceAll(text, AttachMark, "")
	text = strings.ReplaceAll(text, SharePrefix, "")
	return strings.ReplaceAll(text, tag, "")
}

func PublicMessage(id, role, content string, attachmentsJSON, relayFrom *string, at string) map[string]any {
	text, names := content, []string{}
	if role == "user" {
		text, names = SplitAttachments(content)
	}
	fromShare := relayFrom != nil && *relayFrom == ShareSender
	switch {
	case role == "user" && fromShare:
		text = strings.TrimPrefix(text, SharePrefix)
	case role == "assistant":
		text = stripInternalMarks(text)
	}
	if attachmentsJSON != nil {
		if v, err := serdejson.DecodeAny(*attachmentsJSON); err == nil {
			if list, ok := v.([]any); ok {
				for _, a := range list {
					if m, ok := a.(map[string]any); ok {
						if n, ok := m["name"].(string); ok {
							names = append(names, n)
						}
					}
				}
			}
		}
	}
	by := "owner"
	switch {
	case role == "assistant":
		by = "bot"
	case fromShare:
		by = "share"
	}
	atts := make([]any, 0, len(names))
	for _, n := range names {
		atts = append(atts, map[string]any{"name": n})
	}
	return map[string]any{"id": id, "role": role, "by": by, "text": text, "created_at": at, "attachments": atts}
}

func StoredNameOK(name string) bool {
	if len(name) > StoredNameMaxBytes || strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/\\") {
		return false
	}
	for _, r := range name {
		if isControl(r) {
			return false
		}
	}
	return displayName(name) != name
}
