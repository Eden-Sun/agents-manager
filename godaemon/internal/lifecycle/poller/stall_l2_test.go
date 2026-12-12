package poller

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOurOwnPromptLeftInTheBoxGetsOneEnterPerLook(t *testing.T) {
	e := l1New(t, "claude", l1Box("❯ "+l1Prompt))
	e.clock.during = func(n int, _ time.Duration) {
		if n == 2 {
			e.host.screen = l1Busy
		}
	}
	e.watch()
	if want := [][]string{{"pane-" + e.bot, "Enter"}}; !reflect.DeepEqual(e.host.keys, want) {
		t.Fatalf("keys %v, want %v", e.host.keys, want)
	}
	eq(t, len(e.host.typed), 0, "typed")
	eq(t, e.outcome(), "in_flight/ok", "turn")
}

func TestAPromptThatStaysInTheBoxIsNotPastedAgainAndSaysItsEnterWasRetried(t *testing.T) {
	e := l1New(t, "claude", l1Box("❯ "+l1Prompt))
	e.watch()
	eq(t, len(e.host.typed), 0, "typed")
	eq(t, e.budget(), "0", "resend budget")
	eq(t, e.outcome(), "failed/ok", "turn")
	if notes := e.notes(); len(notes) != 1 || !strings.Contains(notes[0], "已嘗試補送一次 Enter") {
		t.Fatalf("notes: %q", notes)
	}
}

func TestAPromptThatVanishedAfterItsEnterIsNotPastedAgain(t *testing.T) {
	e := l1New(t, "claude", l1Box("❯ "+l1Prompt))
	e.clock.during = func(n int, _ time.Duration) {
		if n == 2 {
			e.host.screen = l1Box("❯")
		}
	}
	e.watch()
	eq(t, len(e.host.keys), 1, "enters")
	eq(t, len(e.host.typed), 0, "typed")
	eq(t, e.budget(), "0", "resend budget")
	eq(t, e.outcome(), "failed/ok", "turn")
}

func TestTheStallWatchdogNeverSubmitsWhatIsNotExactlyOurPrompt(t *testing.T) {
	for name, set := range map[string]func(e *l1Env){
		"the user's own words": func(e *l1Env) { e.host.screen = l1Box("❯ 我自己正在打的另一段草稿文字") },
		"our prompt with more typed after it": func(e *l1Env) {
			e.host.screen = l1Box("❯ " + l1Prompt + " but only for the import page")
		},
		"our prompt with its tail rewritten": func(e *l1Env) {
			e.host.screen = l1Box("❯ think more if can be cheaper")
		},
		"claude's dim suggestion of the same words": func(e *l1Env) {
			e.host.screen = l1Box("❯ \x1b[0m\x1b[2m" + l1Prompt + "\x1b[0m")
		},
		"the screen cannot be read": func(e *l1Env) {
			e.host.screen, e.host.readErr = l1Box("❯ "+l1Prompt), errors.New("pane.read refused")
		},
		"the agent is already working": func(e *l1Env) {
			e.host.screen = l1Box("❯ " + l1Prompt)
			e.exec("UPDATE runs SET agent_status='working' WHERE id=?", e.run)
		},
		"the agent waits on a dialog": func(e *l1Env) {
			e.host.screen = l1Box("❯ " + l1Prompt)
			e.exec("UPDATE runs SET agent_status='blocked' WHERE id=?", e.run)
		},
		"the turn is no longer ours": func(e *l1Env) {
			e.host.screen = l1Box("❯ " + l1Prompt)
			e.exec("UPDATE turns SET delivery='unknown' WHERE id=?", e.turn)
		},
		"typing is not allowed here": func(e *l1Env) {
			e.host.screen, e.host.mayType = l1Box("❯ "+l1Prompt), errors.New("shadow")
		},
		"a codex completion menu is still open": func(e *l1Env) {
			e.host.screen = l1Box("❯ " + l1Prompt)
			e.host.dismissed = func() (bool, error) { return false, nil }
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := l1New(t, "claude", "")
			set(e)
			nudged, err := e.w.nudgeLocked(e.ctx, e.state(l1Prompt))
			if err != nil || nudged {
				t.Fatalf("nudged=%v err=%v", nudged, err)
			}
			e.wantUntouched(name)
		})
	}
	e := l1New(t, "claude", l1Box("❯ "+l1Prompt))
	if nudged, err := e.w.nudgeLocked(e.ctx, e.state(l1Prompt)); err != nil || !nudged || len(e.host.keys) != 1 {
		t.Fatalf("control: nudged=%v err=%v keys=%v", nudged, err, e.host.keys)
	}
}

func TestADeadlineThatCannotReadWhatWasSentNeitherPressesNorFails(t *testing.T) {
	e := l1New(t, "claude", l1Box("❯ "+l1Prompt))
	e.ddl("ALTER TABLE messages RENAME TO messages_unreadable")
	rechecks := 0
	e.clock.during = func(_ int, d time.Duration) {
		if d != StallRecheck {
			return
		}
		rechecks++
		e.wantUntouched("unreadable echo")
		eq(t, e.outcome(), "in_flight/ok", "turn")
		e.ddl("ALTER TABLE messages_unreadable RENAME TO messages")
	}
	e.watch()
	eq(t, rechecks, 1, "rechecks")
	eq(t, len(e.host.keys), 1, "Enters")
	eq(t, e.outcome(), "failed/ok", "turn")
	if want := []time.Duration{3 * time.Second, 9 * time.Second, StallRecheck, secs(NudgeGraceSecs)}; !slices.Equal(e.clock.slept, want) {
		t.Fatalf("waits %v, want %v", e.clock.slept, want)
	}
}
