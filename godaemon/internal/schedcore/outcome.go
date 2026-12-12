package schedcore

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Model interface {
	Classify(ctx context.Context, reply string) (string, bool)
}

var (
	refusedMarkers = []string{"拒絕", "不能協助", "無法協助", "無法幫", "cannot assist", "can't help", "i refuse"}
	failedMarkers  = []string{"失敗", "未完成", "沒有完成", "未成功", "無法完成", "failed", "failure", "not completed", "not successful", "could not", "error:", "連線被重置", "連線中斷", "找不到按鈕", "connection reset", "timed out"}
	successMarkers = []string{"已完成", "已成功", "執行成功", "completed successfully", "successfully completed"}
	unsureMarkers  = []string{"無法確認", "待確認", "不確定", "not sure"}
	secretLabels   = []string{"password", "passwd", "pwd", "token", "api_key", "api key", "api-key", "secret", "username", "account", "帳號", "密碼", "口令", "權杖", "bearer "}
	keyPrefixes    = []string{"sk-", "ghp_", "github_pat_", "xoxb-", "xoxp-"}
)

const (
	summaryChars = 200
	longSecret   = 24
)

func valid(s string) bool {
	switch s {
	case "success", "failed", "refused", "unknown":
		return true
	}
	return false
}

func Classify(ctx context.Context, model Model, reply string) string {
	if strings.TrimSpace(reply) == "" {
		return "unknown"
	}
	if model == nil {
		return Rules(reply)
	}
	v, ok := model.Classify(ctx, reply)
	if !ok {
		return Rules(reply)
	}
	if valid(v) {
		return v
	}
	return "unknown"
}

func containsAny(s string, markers []string) bool {
	for _, m := range markers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

func Rules(reply string) string {
	s := strings.ToLower(reply)
	if containsAny(s, refusedMarkers) {
		return "refused"
	}
	failed := containsAny(s, failedMarkers)
	success := containsAny(s, successMarkers) || isBareSuccess(strings.TrimSpace(s))
	if containsAny(s, unsureMarkers) {
		return "unknown"
	}
	switch {
	case success && !failed:
		return "success"
	case !success && failed:
		return "failed"
	default:
		return "unknown"
	}
}

func isBareSuccess(s string) bool {
	switch s {
	case "success", "done", "completed":
		return true
	}
	return false
}

func splitLines(text string) []string {
	var lines []string
	rest := text
	for {
		i := strings.IndexByte(rest, '\n')
		if i < 0 {
			if rest != "" {
				lines = append(lines, rest)
			}
			return lines
		}
		lines = append(lines, strings.TrimSuffix(rest[:i], "\r"))
		rest = rest[i+1:]
	}
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func firstLabel(lower string) (int, int, bool) {
	best, bestLen, found := 0, 0, false
	for _, label := range secretLabels {
		if i := strings.Index(lower, label); i >= 0 && (!found || i < best) {
			best, bestLen, found = i, len(label), true
		}
	}
	return best, bestLen, found
}

func isSecretSeparator(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune("=:：\"'", r)
}

func splitInclusiveSpace(s string) []string {
	var out []string
	start := 0
	for i, r := range s {
		if unicode.IsSpace(r) {
			end := i + utf8.RuneLen(r)
			out = append(out, s[start:end])
			start = end
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func hasLongPart(opaque string) bool {
	parts := strings.FieldsFunc(opaque, func(r rune) bool {
		alnum := ('0' <= r && r <= '9') || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z')
		return !(alnum || strings.ContainsRune("_-/+=.", r))
	})
	for _, p := range parts {
		if len(p) >= longSecret {
			return true
		}
	}
	return false
}

func Redact(text string) string {
	hideNext := false
	var out []string
	for _, line := range splitLines(text) {
		if hideNext {
			if strings.TrimSpace(line) == "" {
				out = append(out, "")
				continue
			}
			hideNext = false
			out = append(out, "[redacted]")
			continue
		}
		idx, labelLen, found := firstLabel(asciiLower(line))
		hideNext = found && strings.TrimFunc(line[idx+labelLen:], isSecretSeparator) == ""
		visible := line
		if found {
			visible = line[:idx]
		}
		var b strings.Builder
		for _, word := range splitInclusiveSpace(visible) {
			opaque := strings.TrimSpace(word)
			lower := asciiLower(opaque)
			key := false
			for _, p := range keyPrefixes {
				key = key || strings.Contains(lower, p)
			}
			urlSecret := strings.Contains(opaque, "://") && strings.Contains(opaque, "@")
			if key || urlSecret || hasLongPart(opaque) {
				b.WriteString("[redacted] ")
			} else {
				b.WriteString(word)
			}
		}
		if found {
			b.WriteString("[redacted]")
		}
		out = append(out, b.String())
	}
	return strings.Join(out, "\n")
}

func Summary(reply string) string {
	r := []rune(Redact(reply))
	if len(r) > summaryChars {
		r = r[:summaryChars]
	}
	return string(r)
}
