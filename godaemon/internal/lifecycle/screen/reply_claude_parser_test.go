package screen

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

const claudeAgentsMdIdle = "▐▛███▛█   Claude Code v2.1.278\n▝▜██████▀  Haiku 4.5 · Claude Max\n  ▝▝ ▝▝    /tmp/demo\n\n⏺ agents-md: no CLAUDE.md found; AGENTS.md loaded: /tmp/demo/AGENTS.md\n\n────────────────────────────────────────────\n❯\n────────────────────────────────────────────\n  u | demo | HAI4.5 | 5h:- | 7d:-\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"

const claudeAgentsMdThenPong = "▐▛███▛█   Claude Code v2.1.278\n▝▜██████▀  Haiku 4.5 · Claude Max\n  ▝▝ ▝▝    /tmp/demo\n\n⏺ agents-md: no CLAUDE.md found; AGENTS.md loaded: /tmp/demo/AGENTS.md\n\n❯ Reply with PONG please\n\n⏺ PONG\n\n────────────────────────────────────────────\n❯\n────────────────────────────────────────────\n  u | demo | HAI4.5 | 5h:- | 7d:-\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"

func extractClaudeWithParser(t *testing.T, text string) (string, bool) {
	t.Helper()
	got, ok, err := ExtractReply("claude", text, claude.NewParser())
	if err != nil {
		t.Fatal(err)
	}
	return got, ok
}

func TestClaudeAgentsMdNoticesAreNeitherTheReplyNorThePrompt(t *testing.T) {
	if got, ok := extractClaudeWithParser(t, claudeAgentsMdIdle); ok {
		t.Errorf("閒置：最後一個 ⏺ 是 plugin 提示，extract = %q", got)
	}
	idleCleaned, _ := CleanScreen("claude", claudeAgentsMdIdle)
	if strings.Contains(idleCleaned, "AGENTS.md") {
		t.Errorf("閒置：%s", idleCleaned)
	}
	if got, ok := extractClaudeWithParser(t, claudeAgentsMdThenPong); !ok || got != "PONG" {
		t.Errorf("extract = %q, %v; want PONG", got, ok)
	}
	cleaned, _ := CleanScreen("claude", claudeAgentsMdThenPong)
	if strings.Contains(cleaned, "AGENTS.md") {
		t.Errorf("%s", cleaned)
	}
	if echo, ok := LastPromptEchoText("claude", claudeAgentsMdThenPong); !ok || echo != "Reply with PONG please" {
		t.Errorf("echo = %q, %v", echo, ok)
	}
}

func TestClaudeExtractReplyDropsANoticeMarkedLine(t *testing.T) {
	screen := "❯ 說點什麼\n⏺ 好的，已完成。\n∷ Interrupted · What should Claude do instead?\n\n❯ \n──────\n"
	if got, ok := extractClaudeWithParser(t, screen); !ok || got != "好的，已完成。" {
		t.Errorf("extract = %q, %v", got, ok)
	}
}

func TestClaudeExtractReplyPrefersMarker(t *testing.T) {
	screen := "❯ Reply with PONG\n⏺ PONG\n✻ Cooked for 5s\n──────\n❯\n"
	if got, ok := extractClaudeWithParser(t, screen); !ok || got != "PONG" {
		t.Errorf("extract = %q, %v", got, ok)
	}
}

func TestClaudeUpdateBannerAboveTheComposerIsNotPartOfTheReply(t *testing.T) {
	const banner = "current: 2.1.276 · latest: 2.1.277 ✔ Update installed · Restart to update"
	screen := "❯ 看一下孫代\n⏺ parent_bot_id 正確指向 is102103。\n  要不要我開一張 UI issue。\n\n✻ Worked for 15s · done 12:49 · 1 shell still running\n                                   " + banner + "\n──────\n❯\n──────\n  xavie | agents-manager | OP5 H 47% | 5h:94%\n"
	if got, ok := extractClaudeWithParser(t, screen); !ok || got != "parent_bot_id 正確指向 is102103。\n  要不要我開一張 UI issue。" {
		t.Fatalf("extract = %q, %v", got, ok)
	}
	for _, variant := range []string{"current: 2.1.276 · latest: 2.1.277", "✔ Update installed · Restart to update"} {
		s := strings.ReplaceAll(screen, banner, variant)
		got, ok := extractClaudeWithParser(t, s)
		if !ok {
			t.Fatalf("%s: no reply", variant)
		}
		if strings.Contains(got, "2.1.27") {
			t.Errorf("%s: banner leaked into %q", variant, got)
		}
		if strings.Contains(got, "Restart") {
			t.Errorf("%s: banner leaked into %q", variant, got)
		}
	}
	talk := "❯ hi\n⏺ 狀態列會印 current: 2.1.276 · latest: 2.1.277 ✔ Update installed · Restart to update，要重啟才套用。\n╭───╮\n│ ❯ │\n╰───╯"
	if got, ok := extractClaudeWithParser(t, talk); !ok || !strings.Contains(got, "要重啟才套用") {
		t.Errorf("talk = %q, %v", got, ok)
	}
}

func TestClaudeAReplyAboveTheSurveyKeepsOnlyTheReply(t *testing.T) {
	survey := readFixture(t, "claude-2.1.281-feedback-survey.txt")
	lines := strings.Split(survey, "\n")
	for i, l := range lines {
		if strings.Contains(l, "How is Claude doing") {
			survey = strings.Join(lines[i:min(i+2, len(lines))], "\n")
			break
		}
	}
	screen := "❯ 做個調查\n⏺ 這是回覆的內容。\n\n✻ Worked for 3s · done 5:08 PM\n\n" + survey + "\n\n───────────\n❯ \n───────────\n  ⏵⏵ accept edits on\n"
	if !tuiprompts.IsFeedbackSurvey(screen) {
		t.Fatal("fixture sanity: the survey is open")
	}
	if got, ok := extractClaudeWithParser(t, screen); !ok || got != "這是回覆的內容。" {
		t.Errorf("extract = %q, %v", got, ok)
	}
}

func TestClaudeAQuotedSurveyInsideAReplyIsKept(t *testing.T) {
	quoted := readFixture(t, "claude-2.1.281-feedback-survey-quoted.txt")
	if tuiprompts.IsFeedbackSurvey(quoted) {
		t.Fatal("引文被當成開著的問卷")
	}
	got, ok := extractClaudeWithParser(t, quoted)
	if !ok {
		t.Fatal("引文是回覆的一部分")
	}
	if !strings.Contains(got, "How is Claude doing this session?") {
		t.Errorf("extract = %s", got)
	}
}
