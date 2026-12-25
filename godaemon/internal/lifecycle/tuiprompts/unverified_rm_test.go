package tuiprompts

import (
	"strings"
	"testing"
)

func TestTheUnverifiedRemovalPromptOf2358IsADangerousRmDialog(t *testing.T) {
	for _, name := range []string{"testdata/claude-2.1.358-unverified-rm.txt", "testdata/claude-2.1.358-unverified-rm-50cols.txt"} {
		screen := mustFixture(name)
		rm, ok := DangerousRmPrompt(screen)
		if !ok || !rm.Unverified || rm.Target != "" {
			t.Fatalf("%s: %+v ok=%v", name, rm, ok)
		}
		if rm.Warning != "Claude Code can't be sure it read this command the way the shell will, so it can't rule out a dangerous removal. Read the command, and don't go ahead if you can't tell what it does." {
			t.Errorf("%s: warning = %q", name, rm.Warning)
		}
		if !strings.HasPrefix(rm.Command, "for i in A B; do echo") || !strings.HasSuffix(rm.Command, "grep -i F028") {
			t.Errorf("%s: command = %q", name, rm.Command)
		}
		if tool, permission := PermissionPrompt(screen); permission {
			t.Errorf("%s: still taken for an ordinary %q permission prompt", name, tool)
		}
		if _, refusal := ParseAnswerableMenu(screen, "claude"); refusal == nil || refusal.Reason != "dangerous" {
			t.Errorf("%s: a bot must not answer it: %+v", name, refusal)
		}
	}
	quoted := "⏺ The screen said:\n  Claude Code can't be sure it read this command\n  Do you want to proceed?\n  1. Yes\n  2. No\n\n────────────\n❯ \n────────────\n"
	if _, ok := DangerousRmPrompt(quoted); ok {
		t.Error("a quote above an idle composer is not the dialog")
	}
}

const notRuledOut = "Dangerous rm operation not ruled out — the shell may read this command differently than it was parsed"

func TestTheRemovalCheckThatCouldNotFinishIsUnverified(t *testing.T) {
	for _, name := range []string{"testdata/claude-2.1.358-rm-not-ruled-out.txt", "testdata/claude-2.1.358-rm-not-ruled-out-50cols.txt"} {
		screen := mustFixture(name)
		rm, ok := DangerousRmPrompt(screen)
		if !ok || !rm.Unverified || rm.Target != "" || rm.Warning != notRuledOut || !strings.HasSuffix(rm.Command, "rm -rf zz-none") {
			t.Fatalf("%s: %+v ok=%v", name, rm, ok)
		}
		if _, refusal := ParseAnswerableMenu(screen, "claude"); refusal == nil || refusal.Reason != "dangerous" {
			t.Errorf("%s: a bot must not answer it: %+v", name, refusal)
		}
	}
	screen := mustFixture("testdata/claude-2.1.358-rm-not-ruled-out.txt")
	if !strings.Contains(screen, " │ "+notRuledOut+"\n") {
		t.Fatal("the fixture changed")
	}
	for _, text := range []string{
		"Dangerous rm operation not ruled out — checking the command took too long",
		"Dangerous rm operation not ruled out — too many command substitutions to analyze (70)",
		"Checking this command took too long, and it may remove files. This requires explicit approval.",
		"This command could not be checked for dangerous rm operations: the shell may read it differently than it was parsed. This requires explicit approval.",
		"This command could not be fully checked for dangerous rm operations: not all of its nested commands or function substitutions could be analyzed. This requires explicit approval.",
	} {
		words := strings.Fields(text)
		for name, shown := range map[string]string{"one line": " │ " + text, "wrapped": " │ " + strings.Join(words[:4], " ") + "\n │ " + strings.Join(words[4:], " ")} {
			rm, ok := DangerousRmPrompt(strings.Replace(screen, " │ "+notRuledOut, shown, 1))
			if !ok || !rm.Unverified || rm.Target != "" || rm.Warning != text {
				t.Errorf("%s, %s: %+v ok=%v", text, name, rm, ok)
			}
		}
	}
	if rm, ok := DangerousRmPrompt(strings.Replace(screen, notRuledOut, "Dangerous rm operation on critical path: /", 1)); !ok || rm.Unverified || rm.Target != "/" {
		t.Errorf("a removal claude did read keeps its target: %+v ok=%v", rm, ok)
	}
}

func TestTheRmdirAndShellScriptBoxesOf2358AreDangerousRmDialogs(t *testing.T) {
	for _, tc := range []struct {
		name string
		want DangerousRm
	}{
		{"rmdir", DangerousRm{Warning: "Dangerous rmdir operation on critical path: /", Target: "/", Command: "rmdir /", CommandRows: 1, Rmdir: true}},
		{"shell-c-unchecked", DangerousRm{Warning: "This shell -c script runs rm and could not be checked", Command: `bash -lc $'rm -rf \x2f*'`, CommandRows: 1, Unverified: true}},
	} {
		for _, cols := range []string{"", "-50cols"} {
			screen := mustFixture("testdata/claude-2.1.358-" + tc.name + cols + ".txt")
			if rm, ok := DangerousRmPrompt(screen); !ok || rm != tc.want {
				t.Errorf("%s%s: %+v ok=%v", tc.name, cols, rm, ok)
			}
			if _, permission := PermissionPrompt(screen); permission {
				t.Errorf("%s%s: still an ordinary permission prompt", tc.name, cols)
			}
			if _, refusal := ParseAnswerableMenu(screen, "claude"); refusal == nil || refusal.Reason != "dangerous" {
				t.Errorf("%s%s: a bot must not answer it: %+v", tc.name, cols, refusal)
			}
		}
	}
	long := "This command passes a shell -c script that runs rm, and Claude Code could not check the script for dangerous removals. Approve only if you have read the script."
	screen := strings.Replace(mustFixture("testdata/claude-2.1.358-shell-c-unchecked.txt"), "This shell -c script runs rm and could not be checked", long, 1)
	if rm, ok := DangerousRmPrompt(screen); !ok || !rm.Unverified || rm.Warning != long {
		t.Errorf("the long wording: %+v ok=%v", rm, ok)
	}
}

func TestADeniedCommandInAShellScriptStaysAPermissionPrompt(t *testing.T) {
	for _, name := range []string{"testdata/claude-2.1.358-shell-c-denied.txt", "testdata/claude-2.1.358-shell-c-denied-50cols.txt"} {
		screen := mustFixture(name)
		if rm, ok := DangerousRmPrompt(screen); ok {
			t.Errorf("%s: taken for a deletion warning: %+v", name, rm)
		}
		if tool, ok := PermissionPrompt(screen); !ok || tool != "Bash" {
			t.Errorf("%s: tool=%q ok=%v", name, tool, ok)
		}
		if _, refusal := ParseAnswerableMenu(screen, "claude"); refusal == nil || refusal.Reason != "permission" {
			t.Errorf("%s: a bot must not answer it: %+v", name, refusal)
		}
	}
}

func TestALongRemovalWarningIsFoundInANarrowPane(t *testing.T) {
	for _, cols := range []string{"", "-50cols", "-40cols", "-34cols"} {
		screen := mustFixture("testdata/claude-2.1.358-rm-long-warning" + cols + ".txt")
		rm, ok := DangerousRmPrompt(screen)
		target := strings.ReplaceAll(rm.Target, " ", "")
		if !ok || target != `"$S"/{con,get,pin,aut,lam,ler,fail,succ,uns,j,chg,x,ip,ip2,loopips}` ||
			!strings.HasPrefix(rm.Warning, "Dangerous rm operation on") || !strings.HasPrefix(rm.Command, `rm -f "${S:?}"/`) {
			t.Errorf("%q: %+v ok=%v", cols, rm, ok)
		}
		if _, permission := PermissionPrompt(screen); permission {
			t.Errorf("%q: still an ordinary permission prompt", cols)
		}
		if _, refusal := ParseAnswerableMenu(screen, "claude"); refusal == nil || refusal.Reason != "dangerous" {
			t.Errorf("%q: a bot must not answer it: %+v", cols, refusal)
		}
	}
	other := mustFixture("testdata/claude-2.1.358-shell-c-denied.txt")
	talk := strings.Replace(other, " Bash command\n", "⏺ Dangerous rm operation on critical path: /\n Bash command\n", 1)
	if rm, ok := DangerousRmPrompt(talk); ok || talk == other {
		t.Errorf("text above the dialog is not its warning: %+v", rm)
	}
}
