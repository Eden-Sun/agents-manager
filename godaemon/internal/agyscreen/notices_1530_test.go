package agyscreen

import "testing"

const agyCtxRule = "──────────────────────────────── ctx 42% ───────────────"

func TestBusyAndStatusReadingSurviveTheCtxPercentDivider(t *testing.T) {
	busy := "● Edited 1 file (a.rs)\nThinking... 12s\n" + agyCtxRule + "\n>\n────────────────────────────────────────────────────────\n  Gemini 3.8 Flash · high\n"
	if !IsBusy(busy) || !ForegroundBusy(busy) {
		t.Fatal("a phase timer above a ctx-labelled divider is busy")
	}
	if _, _, ok := StatusBlockRange(busy); !ok {
		t.Fatal("the status block ends at the labelled divider")
	}
	idle := "  做完了。\n" + agyCtxRule + "\n>\n────────────────────────────────────────────────────────\n  Gemini 3.8 Flash · high\n"
	if IsBusy(idle) || ForegroundBusy(idle) {
		t.Fatal("an idle screen with the label stays idle")
	}
	if !isRule(agyCtxRule) || isRule("ctx 42%") {
		t.Fatal("rule detection")
	}
}

func TestOpenTimeNoticesNowDrawnRightAboveThePromptAreNotADialogOrWork(t *testing.T) {
	for _, notice := range []string{
		"⚠ Conversation already open in another window.",
		"Conversation already open",
		"● Forked conversation. Continuing in the new copy.",
	} {
		screen := "  上一段回覆。\n\n" + notice + "\n────────────────────────────────────────────────────────\n>\n────────────────────────────────────────────────────────\n? for shortcuts    Gemini 3.8 Flash · high\n"
		if d, ok := BlockingDialog(screen); ok {
			t.Fatal(notice, d)
		}
		if IsBusy(screen) || ForegroundBusy(screen) {
			t.Fatal("an open-time notice above the prompt is not work in progress", notice)
		}
		labelled := "  上一段回覆。\n\n" + notice + "\n" + agyCtxRule + "\n>\n────────────────────────────────────────────────────────\n"
		if _, ok := BlockingDialog(labelled); ok || IsBusy(labelled) {
			t.Fatal(notice)
		}
	}
}

func TestAOneTimeApprovalForAHookAskIsThePermissionDialog(t *testing.T) {
	screen := `● Called manage_task (ctrl+o to expand)

Tool
────────────────────────────────────────────────────────────────────────────────

Requesting permission for:
   manage_task

Allow calling this tool?
> 1. Yes, allow once
  2. No, cancel

  ↑/↓ Navigate
esc to cancel                                                     Gemini 4 Neon · low
`
	d, ok := BlockingDialog(screen)
	if !ok || d != Permission || d.Reason() != "dialog_open" {
		t.Fatal(d, ok)
	}
}

func TestAOneTimeApprovalForAHookFlaggedCommandIsThePermissionDialog(t *testing.T) {
	screen := `● Called run_command (ctrl+o to expand)

Run this command?
pkill -f node
Reason: 擋下廣域 kill：目標不是數字 PID
> 1. Yes, allow once
  2. No, cancel

  ↑/↓ Navigate
esc to cancel                                                     Gemini 4 Neon · low
`
	d, ok := BlockingDialog(screen)
	if !ok || d != Permission || d.Reason() != "dialog_open" {
		t.Fatal(d, ok)
	}
	if IsBusy(screen) || ForegroundBusy(screen) {
		t.Fatal("an open approval prompt is waiting on the user, not work in progress")
	}
}
