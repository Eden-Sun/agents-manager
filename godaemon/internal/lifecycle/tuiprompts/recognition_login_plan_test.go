package tuiprompts

import (
	"strings"
	"testing"
)

func TestThe2137ExitPlanModeDialogIsAPlanApproval(t *testing.T) {
	screen := mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.337-plan-exit-dialog.txt")
	if !IsPlanApprovalDialog(screen) {
		t.Error("exit plan mode dialog should be a plan approval")
	}
	if got, ok := PermissionPrompt(screen); !ok || got != "Plan" {
		t.Errorf("PermissionPrompt = %q, %v; want Plan", got, ok)
	}
}

func TestAReplyQuotingTheExitPlanModeDialogIsNotOne(t *testing.T) {
	quoted := "⏺ 剛才的畫面是這樣：\n  Exit plan mode?\n  Claude wants to exit plan mode\n  ❯ 1. Yes, and switch to default (ask each time) for this session\n    2. No\n\n────────────────────\n❯ \n────────────────────\n  AGM | Opus 5 | 5h:80%\n"
	if IsPlanApprovalDialog(quoted) {
		t.Error("quoted exit plan mode dialog is not a dialog")
	}
	if got, ok := PermissionPrompt(quoted); ok {
		t.Errorf("PermissionPrompt on quoted dialog = %q, want none", got)
	}
}

func TestThe2137PermissionFramesAndNoticesAreClassified(t *testing.T) {
	cases := []struct{ tool, file string }{
		{"Bash", "../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.337-bash-permission.txt"},
		{"Edit", "../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.337-edit-permission.txt"},
		{"Write", "../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.337-write-permission.txt"},
		{"Fetch", "../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.337-fetch-permission.txt"},
	}
	for _, c := range cases {
		got, ok := PermissionPrompt(mustRustFixture(c.file))
		if !ok || got != c.tool {
			t.Errorf("2.1.337 %s: PermissionPrompt = %q, %v", c.tool, got, ok)
		}
	}
	if _, ok := DangerousRmPrompt(mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.337-dangerous-rm.txt")); !ok {
		t.Error("2.1.337 dangerous rm should be recognised")
	}
	if !AwaitsMenuChoice(mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.337-ask-user-question.txt")) {
		t.Error("2.1.337 ask-user-question should await a menu choice")
	}
	if !IsNotLoggedInReply(mustRustFixture("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.337-not-logged-in.txt")) {
		t.Error("2.1.337 not-logged-in should be recognised")
	}
}

func TestANotLoggedInNoticeUnderThe2137MarkerIsRecognised(t *testing.T) {
	if !IsNotLoggedInReply("❯ hi\n∷ Not logged in · Please run /login\n\n❯ \n") {
		t.Error("∷ marker notice should be recognised")
	}
	if !IsNotLoggedInReply("❯ hi\n⎿  Not logged in · Please run /login\n\n❯ \n") {
		t.Error("⎿ notice should be recognised")
	}
	if IsNotLoggedInReply("⏺ 範例：\n  ∷ Not logged in · Please run /login\n\n❯ \n") {
		t.Error("縮排的引文不是通知列")
	}
}

func TestANotLoggedInReplyIsRecognisedOnlyAsTheLatestErrorLine(t *testing.T) {
	if !IsNotLoggedInReply(notLoggedIn) {
		t.Fatal("screens::NOT_LOGGED_IN should be recognised")
	}
	quoted := "⏺ 協調者畫面是「Not logged in · Please run /login」，我已經請使用者處理。\n\n❯ \n  AGM | Opus 5 | 5h:80%\n"
	if IsNotLoggedInReply(quoted) {
		t.Error("quoted notice in prose is not the latest error")
	}
	recovered := notLoggedIn + strings.Repeat("⏺ 已處理一則申請。\n", 30)
	if IsNotLoggedInReply(recovered) {
		t.Error("an older notice followed by answered turns is not current")
	}
}

const grokTrustCentred = "  main ~/p/h/projects/rt\n\n⠀⠀⠀⠀⠀⠀⣀⣀⡀\nDo you trust the contents of this directory?\n                /Users/me/project/sample-agents/projects/rt\n\nGrok Build may run or modify contents in this directory,\n              posing security risks.\n\nYes, proceed                 y\n                  No, quit                     n\n\nGrok Build  1.0.34 [stable]\n"

func TestGrokTrustDialogIsRecognisedEvenWhenCentredAndWrapped(t *testing.T) {
	if !IsGrokTrustDialog(grokTrustCentred) {
		t.Error("centred and wrapped grok trust dialog should be recognised")
	}
	if IsGrokTrustDialog("> Do you trust the contents of this directory? I asked grok that yesterday.") {
		t.Error("prose mention is not the dialog")
	}
}

func TestAWrappedGrokTrustKeyIsStillTheDialog(t *testing.T) {
	screen := "Do you trust the contents of this directory?\n/Users/me/project\n\nYes, proceed\n                 y\nNo, quit\n                 n\n\nGrok Build  1.0.34\n"
	if !IsGrokTrustDialog(screen) {
		t.Error("wrapped key rows should still be the dialog")
	}
}

func TestGrokTrustLookalikeWithoutTheLiveChoiceKeysIsNotADialog(t *testing.T) {
	printed := "⏺ Example output from a previous trust prompt:\nDo you trust the contents of this directory?\nYes, proceed\nNo, quit\nGrok Build 1.0.46\n"
	if IsGrokTrustDialog(printed) {
		t.Error("a lookalike without the y/n controls must never authorize a keypress")
	}
}

func TestAReplyPrintingTheCompleteTrustPromptIsNotTheLiveDialog(t *testing.T) {
	printed := "⏺ Reference from the Grok trust screen:\n" +
		"Do you trust the contents of this directory?\n" +
		"/home/user/project\n" +
		"Grok Build may run or modify contents in this directory,\n" +
		"posing security risks.\n" +
		"Yes, proceed                 y\n" +
		"No, quit                     n\n" +
		"Grok Build 1.0.46\n" +
		"● That was an example; continuing the explanation now.\n"
	if IsGrokTrustDialog(printed) {
		t.Error("a response that reproduces every visible trust control must never authorize a keypress")
	}
}

func TestAReplyQuotingTheGrokTrustDialogIsNotTheDialogItself(t *testing.T) {
	quoted := "⏺ grok 的 trust 對話框長這樣，三段字缺一不可：\n" +
		"  Do you trust the contents of this directory?\n" +
		"  Yes, proceed\n" +
		"  No, quit\n" +
		"  我已經在 pane_ready_for_prompt 補上判斷，關掉之後再送 prompt。\n" +
		"────────────────────\n" +
		"❯\n" +
		"────────────────────\n" +
		"  15m2dg | agents-manager | grok | 5h:96%\n"
	if IsGrokTrustDialog(quoted) {
		t.Error("畫面上沒有真的框，只是回覆引了原文")
	}
}

func TestRecognisesTheLoginMenuEvenWhenWrapped(t *testing.T) {
	screen := "Welcome to Claude Code v2.1.263\n\nSelect login\n method:\n\n❯ 1. Claude account with subscription · Pro, Max\n   2. Anthropic Console account · API usage billing\n"
	if !IsLoginMenu(screen) {
		t.Error("wrapped login menu should be recognised")
	}
	if IsLoginMenu("❯ 1. Yes, proceed\n  2. No, exit\nIs this a project you trust?") {
		t.Error("a permission menu is not the login menu")
	}
	if IsLoginMenu("the user asked about 'select login method' in the docs") {
		t.Error("prose mention is not the login menu")
	}
}
