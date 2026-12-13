package tuiprompts

import (
	"strings"
	"testing"
)

func TestAutoModeHookEditApprovalIsAPermissionPrompt(t *testing.T) {
	screen := mustFixture("testdata/claude-2.1.346-auto-mode-hook-edit-approval.txt")
	tool, ok := PermissionPrompt(screen)
	if !ok || tool != "Edit" {
		t.Fatalf("hook-edit approval = %q, %v", tool, ok)
	}
	if !ScreenHasAnswerablePrompt(screen) {
		t.Error("hook-edit approval should be answerable")
	}
	if _, refusal := ParseAnswerableMenu(screen, "claude"); refusal == nil || refusal.Reason != "permission" {
		t.Errorf("hook-edit approval must refuse auto-answer as permission, got %+v", refusal)
	}
	noQuestion := strings.Replace(screen, " Do you want to allow this edit?\n", "", 1)
	tool, ok = PermissionPrompt(noQuestion)
	if !ok || tool != "Edit" {
		t.Errorf("approval with only the auto-mode lead = %q, %v", tool, ok)
	}
	leadOnly := strings.Replace(screen, " Update file\n", "", 1)
	if tool, ok := PermissionPrompt(leadOnly); !ok || tool == "" {
		t.Errorf("approval with lead and path but no tool title = %q, %v", tool, ok)
	}
	quoted := "⏺ 2.1.346 的框長這樣：\n" + screen + idleClaude
	if _, ok := PermissionPrompt(quoted); ok {
		t.Error("quoted hook-edit approval is not the approval")
	}
}

func TestAutoModeUncheckedDenialLeavesTheComposerIdle(t *testing.T) {
	screen := mustFixture("testdata/claude-2.1.346-auto-mode-unchecked-denied.txt")
	assertNoDialogRecognised(t, screen, "2.1.346 auto_mode_unchecked denial")
	if ScreenHasAnswerablePrompt(screen) {
		t.Error("a finished auto-mode denial has nothing to answer")
	}
}

func TestAgyOneTimeApprovalForAHookFlagIsRefusedAsPermission(t *testing.T) {
	screen := "● Called run_command (ctrl+o to expand)\n\nRun this command?\npkill -f node\nReason: 擋下廣域 kill：目標不是數字 PID\n> 1. Yes, allow once\n  2. No, cancel\n\n  ↑/↓ Navigate\nesc to cancel                                                     Gemini 4 Neon · low\n"
	menu, refusal := ParseAnswerableMenu(screen, "agy")
	if refusal == nil || refusal.Reason != "permission" {
		t.Fatalf("one-time approval must refuse auto-answer as permission, got menu=%+v refusal=%+v", menu, refusal)
	}
}
