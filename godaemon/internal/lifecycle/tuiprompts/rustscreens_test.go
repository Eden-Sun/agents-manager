package tuiprompts

import (
	"os"
)

func mustRustFixture(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	return string(b)
}

var updateNotice = "Update installed · Restart to update"
var autoMode = "╭──────────────────────────────────────────────────────────────────────────────╮\n │ Auto mode lets Claude handle permission prompts automatically. Claude will   │\n │ check each action against your settings and only ask when something looks    │\n │ risky.                                                                       │\n │                                                                              │\n │ ❯ Yes, set auto mode as my default permission mode                           │\n │   No, keep bypass permissions                                                │\n │                                                                              │\n │ Enter to confirm · Esc to cancel                                             │\n ╰──────────────────────────────────────────────────────────────────────────────╯\n  build | agents-manager | Opus 5 | 5h:96%\n"
var notLoggedIn = "▐▛███▜▌   Claude Code v2.1.280\n▝▜█████▛▘  Opus 5 · Claude Max\n  ▘▘ ▝▝    ~/.config/agents-manager/supervisor/AGM-responder\n\n❯ [agents-manager daemon] 協調事件 3 則\n  ⎿  Not logged in · Please run /login\n   · Run in another terminal: security unlock-keychain\n\n────────────────────────────────────────────────────────────────\n❯ \n────────────────────────────────────────────────────────────────\n  AGM-responder | Opus 5 H | 5h:- | 7d:-\n"
var feedbackSurvey = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-feedback-survey.txt")
var feedbackSurveyQuoted = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-feedback-survey-quoted.txt")
var onboardingTheme = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.278-onboarding-theme.txt")
var reportQuotingOnboarding = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.280-report-quoting-onboarding.txt")
var dangerousRm = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-dangerous-rm.txt")
var manualModeFinished2288 = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.288-manual-mode-finished.txt")
var idleClaude = "────────────────────\n❯\n────────────────────\n  15m2dg | agents-manager | Opus 5 31% | 5h:96%\n"
var sessionPaused = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-session-paused.txt")
var dangerousRmAutoDenied = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-dangerous-rm-auto-denied.txt")
var dangerousRmOneRow = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-dangerous-rm-one-row.txt")
var dangerousRm2286OneRow = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.286-dangerous-rm-one-row.txt")
var dangerousRm2289LongHeredoc = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.289-dangerous-rm-long-heredoc.txt")
var dangerousRm2289Countdown30rows = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.289-dangerous-rm-countdown-30rows.txt")
var dangerousRm2286Multiline = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.286-dangerous-rm-multiline.txt")
var permission2286Bash = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.286-bash-permission.txt")
var permission2286Read1Of3 = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.286-read-permission-1-of-3.txt")
var permission2286Read2Of3 = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.286-read-permission-2-of-3.txt")
var permission2286Fetch = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.286-fetch-permission.txt")
var permission2287Bash = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-bash-permission.txt")
var permission2287Write = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-write-permission.txt")
var permission2287Fetch = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-fetch-permission.txt")
var permission2287Mcp = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-mcp-permission.txt")
var permission2287Websearch = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-websearch-permission.txt")
var permission2287BashQueueFirst = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-bash-queue-first.txt")
var permission2287BashQueueSecond = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-bash-queue-second.txt")
var permission2287Read1Of3 = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-read-permission-1-of-3.txt")
var permission2287Read2Of3 = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-read-permission-2-of-3.txt")
var heldMessage2287 = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-held-message.txt")
var heldMessage2332 = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.332-held-message-always.txt")
var heldMessage2332DeliverCursor = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.332-held-message-deliver-cursor.txt")
var permission2287BashWithHeldQueued = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-bash-with-held-queued.txt")
var grok1046Trust = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/grok-1.0.46-trust-dialog.txt")
var dangerousRmM12 = "Dangerous rm operation on statically-unresolvable target: /Users/…/web/docs/screenshots/pin-3rows/*\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n Esc to cancel · Tab to amend\n"
var dangerousRmVariable = "\n────────────────────────────────────────────────────────────────────────────────\n Bash command\n\n   │ D=$(cat /tmp/.origin_dir); P=northwinds-com-tw\n   │ shred -u \"$D\"/origin.key 2>/dev/null || rm -f \"$D\"/*; rmdir \"$D\" 2>/dev/null\n   Install origin cert on LB and clean up key\n\n │ Dangerous rm operation on possibly-empty variable path: \"$D\"/* in `rm -f \"$D\"/*`\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel · Tab to amend\n"
var survey = "\n ● How is Claude doing this session? (optional)\n   1: Bad    2: Fine   3: Good   0: Dismiss\n\n > │\n"
var surveyWrapped = "\n│ ● How is Claude doing   │\n│ this session?           │\n│ (optional)              │\n│   1: Bad    2: Fine     │\n│   3: Good   0: Dismiss  │\n│ ╭──────────────────────╮ │\n│ │ >                    │ │\n│ ╰──────────────────────╯ │\n│ claude | model | 42%      │\n│ ⏵⏵ bypass permissions on │\n"
var permission = "\n ⏺ Bash(rm -rf ./target/debug)\n ╭──────────────────────────────────────╮\n │  Do you want to proceed?             │\n │  ❯ 1. Yes                            │\n │    2. No, and tell Claude what to do │\n ╰──────────────────────────────────────╯\n"
var switchModel = "  ⎿  Interrupted · What should Claude do instead?\n▔▔▔▔▔▔▔▔▔▔\n   Switch model?\n   Your next response will be slower and use more tokens\n   This conversation is cached for the current model. Switching to Haiku 4.5 means the full history gets re-read on your next message.\n   ❯ 1. Yes, switch to Haiku 4.5\n     2. No, go back\n"
var changeEffort = "  ✻ Cooked for 2m 16s · done 08:17\n▔▔▔▔▔▔▔▔▔▔\n   Change effort level?\n   Your next response will be slower and use more tokens\n\nThis conversation is cached for the current effort level. Switching to low means the full history gets re-read on your next message.\n\n❯ 1. Yes, switch to low\n  2. No, go back\n"
var quotedReport = "⏺ 原因：claude 2.1.x 的 /effort 跳的是跟 /model 同一種確認框，但標題是「Change effort level?」。\n  - 改動：daemon/src/tui_prompts.rs 的偵測改成 \"switch model?\" || \"change effort level?\"，另兩個條件（yes, switch to / no, go back）不變；加了一條用截圖真畫面的測試。\n  - 驗證：cargo test -p agents-managerd tui_prompts → 8 passed 0 failed。\n  - 沒動 lifecycle.rs（有別人未提交的改動），所以函式名仍是 is_switch_model_dialog、提示字仍寫「Switch model?」。\n  - 要生效需重建 release 並重啟 daemon，這要 AGM 核准，我沒有執行。\n────────────────────\n❯\n────────────────────\n  15m2dg | agents-manager | Opus 5 31% | 5h:96%\n  ⏵⏵ bypass permissions on\n"
var toolRunning = mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/answerable_fixtures/claude-false-blocked-tool-running.txt")
var emptyPromptHint = "⏺ Request failed: 500 Internal Server Error\n  ⎿  Error: server overloaded, try again later\n\n─────────────────────────────────────────────────────────────\n❯ Try again or type /help for assistance\n─────────────────────────────────────────────────────────────\n  main | my-bot | claude-3-7-sonnet | 100% left\n  ⏵⏵ bypass permissions on\n"
var queuedPrompt = "⏺ Searching codebase...\n  ⎿  Found 12 files\n\n* Thinking… (4s · 1.2k tokens)\n\n─────────────────────────────────────────────────────────────\n❯ Fix the broken test\n  Queued · ctrl+x ctrl+s to send now\n─────────────────────────────────────────────────────────────\n  main | my-bot | claude-3-7-sonnet | 98% left\n  ⏵⏵ bypass permissions on\n"
var trustPrompt = "Do you trust the contents of this project?\n/home/ubuntu/project\n\nSettings files that will be loaded:\n  ⚠ .claude/settings.json (runs commands)\n  ✔ .claude.json\n\n❯ 1. Yes, I trust this folder\n  2. No, exit\n\nEnter to select · Esc to cancel\n"
var planCard = "─────────────────────────────────────────────────────────────\nApprove subagent plan?\nThe subagent wants to edit files and run commands.\n\n❯ Yes, and switch to default (ask each time) for this session\n  No\n\nUse arrow keys to navigate · Enter to select\n"
