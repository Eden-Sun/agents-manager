package hookrecv

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	minClippedPromptChars = 8
	ResendClockSkew       = 2 * time.Second
)

func squashWS(s string) string { return strings.Join(strings.Fields(s), " ") }

func promptIdentityCandidates(s string) []string {
	c := []string{squashWS(s)}
	if strings.Contains(s, "\t") {
		c = append(c, squashWS(strings.ReplaceAll(s, "\t", "")))
	}
	slices.Sort(c)
	return slices.Compact(c)
}

func PromptTextsMatch(left, right string) bool {
	if strings.TrimSpace(left) == "" || strings.TrimSpace(right) == "" {
		return false
	}
	for _, l := range promptIdentityCandidates(left) {
		for _, r := range promptIdentityCandidates(right) {
			if l == "" || r == "" {
				continue
			}
			if l == r {
				return true
			}
			short, long := l, r
			if utf8.RuneCountInString(l) > utf8.RuneCountInString(r) {
				short, long = r, l
			}
			if utf8.RuneCountInString(short) >= minClippedPromptChars && strings.Contains(long, short) {
				return true
			}
		}
	}
	return false
}

func answersAnotherPrompt(prompt, hookUser *string) bool {
	if prompt == nil || hookUser == nil || strings.TrimSpace(*prompt) == "" || strings.TrimSpace(*hookUser) == "" {
		return false
	}
	return !PromptTextsMatch(*prompt, *hookUser)
}

func AnswersNoneOf(prompts []string, hookUser *string) bool {
	if len(prompts) == 0 {
		return false
	}
	for _, p := range prompts {
		if !answersAnotherPrompt(&p, hookUser) {
			return false
		}
	}
	return true
}

func HookUserIsNew(existing []string, incoming string) bool {
	if strings.TrimSpace(incoming) == "" {
		return false
	}
	return !slices.ContainsFunc(existing, func(e string) bool { return PromptTextsMatch(e, incoming) })
}

func AnsweredStatus(status string) bool {
	return status == "completed" || status == "completed_fallback" || status == "failed"
}

func parseTime(s *string) (rstime.Time, bool) {
	if s == nil {
		return rstime.Time{}, false
	}
	return rstime.ParseRFC3339(*s)
}

func IsStaleResend(answeredText string, answeredAt *string, resent string, startedAt *string) bool {
	if !PromptTextsMatch(answeredText, resent) {
		return false
	}
	started, ok := parseTime(startedAt)
	if !ok {
		return true
	}
	done, ok := parseTime(answeredAt)
	if !ok {
		return false
	}
	return started.Add(ResendClockSkew).Compare(done) < 0
}

func InterruptTargetsTurn(promptID, remembered *string) bool {
	return promptID != nil && remembered != nil && *promptID == *remembered
}

func GrokReplyIsFailure(reply string) bool {
	if classify.IsQuotaExhaustion(reply) {
		return true
	}
	return slices.ContainsFunc(lines(reply), func(l string) bool {
		low := asciiLower(strings.TrimSpace(l))
		_, hit := screen.GrokLimitHitLine(l)
		return hit || strings.HasPrefix(low, "turn failed") || strings.HasPrefix(low, "api error")
	})
}
