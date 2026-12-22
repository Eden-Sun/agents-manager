package prompt

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/surveywatch"
)

const summaryMenu = "This session is 11h 9m old and 340.1k tokens.\nResuming the full session uses a lot of your usage limits. Resuming from a summary uses less.\n❯ 1. Resume from summary (instant, recommended)\n  2. Resume full session as-is\n  3. Don't ask again\nenter to confirm · esc to cancel\n"

func summaryOn(n int) string {
	rows := []string{"1. Resume from summary", "2. Resume full session as-is", "3. Don't ask again"}
	s := strings.Replace(summaryMenu, "❯ 1.", "  1.", 1)
	if n >= 1 && n <= len(rows) {
		s = strings.Replace(s, "  "+rows[n-1], "❯ "+rows[n-1], 1)
	}
	return s
}

func moveSummary(screen, key string) string {
	choice, ok := tuiprompts.ColdResumeChoice(screen)
	if !ok {
		return screen
	}
	switch {
	case key == "down" && choice == tuiprompts.ResumeSummary:
		return summaryOn(2)
	case key == "down" && choice == tuiprompts.ResumeFullSession:
		return summaryOn(3)
	case key == "enter" && choice == tuiprompts.ResumeDontAskAgain:
		return idleScreen
	}
	return screen
}

func TestSummaryResumeRecognitionAndQuotedScreens(t *testing.T) {
	for n, want := range map[int]tuiprompts.ResumeChoice{0: tuiprompts.ResumeUnfocused, 1: tuiprompts.ResumeSummary, 2: tuiprompts.ResumeFullSession, 3: tuiprompts.ResumeDontAskAgain} {
		choice, ok := tuiprompts.ColdResumeChoice(summaryOn(n))
		if !ok || choice != want {
			t.Fatalf("cursor %d: %v %v", n, choice, ok)
		}
	}
	for _, screen := range []string{
		"● " + summaryMenu,
		"● " + summaryMenu + "────────────────\n❯\n────────────────\n",
		summaryMenu + "● quoted example\n",
		summaryMenu + "────────────────\n❯ draft\n────────────────\n",
		strings.Replace(summaryMenu, "enter to confirm · esc to cancel", "", 1),
		strings.Replace(summaryMenu, "Resume full session as-is", "Resume full session", 1),
		strings.Replace(summaryMenu, "3. Don't ask again", "3. Cancel", 1),
		strings.Replace(summaryMenu, "Resuming from a summary uses less.", "", 1),
		strings.Replace(summaryMenu, "Resuming the full session", "────────────────\nResuming the full session", 1),
		strings.Replace(summaryMenu, "❯ 1.", "  2. Resume full session as-is\n❯ 1.", 1),
		strings.Replace(summaryMenu, "  2. Resume full session", "❯ 2. Resume full session", 1),
	} {
		if _, ok := tuiprompts.ColdResumeChoice(screen); ok {
			t.Fatalf("accepted quote or incomplete menu: %q", screen)
		}
	}
	for _, screen := range []string{
		"● old output\n" + summaryMenu,
		strings.Replace(summaryMenu, "usage limits. Resuming", "usage limits.\n  Resuming", 1),
		strings.Replace(summaryMenu, "Don't", "Don’t", 1),
		"\x1b[1m" + summaryMenu + "\x1b[0m",
	} {
		if choice, ok := tuiprompts.ColdResumeChoice(screen); !ok || choice != tuiprompts.ResumeSummary {
			t.Fatalf("valid menu rejected: %q", screen)
		}
	}
}

func TestSummaryResumeStartupSelectsOnlyThirdOption(t *testing.T) {
	for n, want := range map[int][][]string{1: {{"down"}, {"down"}, {"enter"}}, 2: {{"down"}, {"enter"}}, 3: {{"enter"}}} {
		t.Run(string(rune('0'+n)), func(t *testing.T) {
			e := newMenuEnv(t, summaryOn(n))
			e.client.onKey = moveSummary
			exec(t, e.store, "UPDATE runs SET state='starting' WHERE id='r'")
			if got := e.menu.AfterStart(testCtx, "claude", "r", herdr.StatusBlocked, nil); got != herdr.StatusIdle {
				t.Fatalf("startup status: %s", got)
			}
			if !reflect.DeepEqual(e.client.keys, want) {
				t.Fatal(e.client.keys)
			}
		})
	}
}

func TestSummaryResumeSurveyTickSelectsOnlyThirdOption(t *testing.T) {
	e := newMenuEnv(t, summaryOn(1))
	e.client.onKey = moveSummary
	e.run.AgentStatus = "blocked"
	locked, status, flush := false, 0, 0
	p := surveywatch.Ports{
		ActiveRuns:        func(context.Context) ([]db.Run, error) { return []db.Run{e.run}, nil },
		ObserveClaudeMenu: func(context.Context, *db.Run, []string) (bool, error) { return false, nil },
		ForgetPaused:      func(context.Context, []db.Run) {}, ForgetDangerousRm: func(context.Context, []db.Run) {},
		ReblockIfPrompt:    func(context.Context, db.Run) (bool, error) { return false, nil },
		SettleStaleWorking: func(context.Context, db.Run) (bool, error) { return false, nil },
		TryBotLock:         func(string) (func(), bool) { locked = true; return func() { locked = false }, true },
		AcceptResumeMenu:   e.menu.AcceptIfShown,
		BotStatusChanged: func(context.Context, string) {
			if !locked {
				t.Error("status outside lock")
			}
			status++
		},
		ScheduleFlushQueued: func(string) {
			if !locked {
				t.Error("flush outside lock")
			}
			flush++
		},
		DangerousRmOpen: func(string) bool { return false },
		DismissSurvey:   func(context.Context, db.Run) {}, ObserveDangerousRm: func(context.Context, db.Run) {},
		ObserveLimitMenu:    func(context.Context, db.Run) {},
		SessionPausedForced: func(string) bool { return false }, ObserveSessionPause: func(context.Context, db.Run) {},
		ObserveCodexMigrate: func(context.Context, db.Run) {}, ObserveBlocked: func(context.Context, db.Run) {},
		ObserveCodexAsk: func(context.Context, db.Run) {}, SettleFalseBlocked: func(context.Context, db.Run) (bool, error) { return false, nil },
	}
	w, err := surveywatch.New(p)
	if err != nil {
		t.Fatal(err)
	}
	w.SurveyTick(testCtx)
	if !reflect.DeepEqual(e.client.keys, [][]string{{"down"}, {"down"}, {"enter"}}) || status != 1 || flush != 1 || locked {
		t.Fatalf("keys=%v status=%d flush=%d locked=%v", e.client.keys, status, flush, locked)
	}
}

func TestSummaryResumeStopsWhenCursorDoesNotAdvance(t *testing.T) {
	e := newMenuEnv(t, summaryOn(1))
	e.client.onKey = func(screen, key string) string { return screen }
	if ok, err := e.menu.AcceptIfShown(testCtx, e.run); ok || !isPending(err) {
		t.Fatalf("accepted=%v err=%v", ok, err)
	}
	if !reflect.DeepEqual(e.client.keys, [][]string{{"down"}}) {
		t.Fatal(e.client.keys)
	}
}

func TestSummaryResumeUnfocusedNeverSendsAKey(t *testing.T) {
	e := newMenuEnv(t, summaryOn(0))
	if ok, err := e.menu.AcceptIfShown(testCtx, e.run); ok || !isPending(err) {
		t.Fatalf("accepted=%v err=%v", ok, err)
	}
	if len(e.client.keys) != 0 {
		t.Fatal(e.client.keys)
	}
}

func TestSummaryResumeRejectsQuotedInputBeforeKeys(t *testing.T) {
	for name, screen := range map[string]string{
		"prompt on title":         "❯ " + summaryOn(3),
		"ascii prompt":            "> " + summaryOn(3),
		"boxed prompt":            "│ ❯ " + summaryOn(3),
		"input above title":       "────────────────\n❯ a draft\n" + summaryOn(3),
		"empty input above title": "────────────────\n❯\n" + summaryOn(3),
		"input with quoted rule":  "❯ a draft\n────────────────\n" + summaryOn(3),
		"input with output mark":  "❯ a draft\n● example\n" + summaryOn(3),
		"long input":              "❯ a draft\n" + strings.Repeat("a line of the draft\n", 26) + summaryOn(3),
		"old menu before quote":   actualMenu(t) + "❯ " + summaryOn(3),
		"complete input box":      "────────────────\n❯ a draft\n" + summaryOn(3) + "────────────────\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := tuiprompts.ColdResumeChoice(screen); ok {
				t.Fatal("quoted input was recognized as a menu")
			}
			e := newMenuEnv(t, screen)
			if ok, err := e.menu.AcceptIfShown(testCtx, e.run); ok || err != nil || len(e.client.keys) != 0 {
				t.Fatalf("accepted=%v err=%v keys=%v", ok, err, e.client.keys)
			}
		})
	}
}

func TestSummaryResumeStopsIfMenuIdentityChangesAfterDown(t *testing.T) {
	for name, replacement := range map[string][2]string{
		"title":       {"11h 9m", "12h 9m"},
		"token count": {"340.1k", "341.1k"},
		"option text": {"instant, recommended", "another session"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMenuEnv(t, summaryOn(1))
			e.client.onKey = func(screen, key string) string {
				return strings.Replace(moveSummary(screen, key), replacement[0], replacement[1], 1)
			}
			if ok, err := e.menu.AcceptIfShown(testCtx, e.run); ok || !isPending(err) {
				t.Fatalf("accepted=%v err=%v", ok, err)
			}
			if !reflect.DeepEqual(e.client.keys, [][]string{{"down"}}) {
				t.Fatalf("keys=%v", e.client.keys)
			}
		})
	}
}

func TestSummaryResumeStopsWhenMenuChangesAfterDown(t *testing.T) {
	for name, changed := range map[string]string{
		"old menu":       actualMenu(t),
		"gone":           idleScreen,
		"jumped":         summaryOn(3),
		"missing option": strings.Replace(summaryOn(2), "  3. Don't ask again\n", "", 1),
		"missing footer": strings.Replace(summaryOn(2), "enter to confirm · esc to cancel\n", "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			e := newMenuEnv(t, summaryOn(1))
			e.client.onKey = func(screen, key string) string { return changed }
			if ok, err := e.menu.AcceptIfShown(testCtx, e.run); ok || !isPending(err) {
				t.Fatalf("accepted=%v err=%v", ok, err)
			}
			if !reflect.DeepEqual(e.client.keys, [][]string{{"down"}}) {
				t.Fatal(e.client.keys)
			}
		})
	}
}

func TestSummaryResumeRedrawRemainsPendingUntilNextAttempt(t *testing.T) {
	for name, partial := range map[string]string{
		"missing option": strings.Replace(summaryOn(2), "  3. Don't ask again\n", "", 1),
		"missing footer": strings.Replace(summaryOn(2), "enter to confirm · esc to cancel\n", "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			e := newMenuEnv(t, summaryOn(1))
			e.client.onKey = func(screen, key string) string { return partial }
			if ok, err := e.menu.AcceptIfShown(testCtx, e.run); ok || !isPending(err) {
				t.Fatalf("redraw accepted=%v err=%v", ok, err)
			}
			if !reflect.DeepEqual(e.client.keys, [][]string{{"down"}}) {
				t.Fatalf("keys during redraw: %v", e.client.keys)
			}
			e.client.setScreen(summaryOn(2))
			e.client.onKey = moveSummary
			if ok, err := e.menu.AcceptIfShown(testCtx, e.run); !ok || err != nil {
				t.Fatalf("retry accepted=%v err=%v", ok, err)
			}
			if !reflect.DeepEqual(e.client.keys, [][]string{{"down"}, {"down"}, {"enter"}}) {
				t.Fatalf("keys after retry: %v", e.client.keys)
			}
		})
	}
}

func TestSummaryResumeRechecksScreenAndAuthorityBeforeEachKey(t *testing.T) {
	for _, mode := range []string{"screen", "authority", "run"} {
		for _, at := range []int{2, 3} {
			t.Run(mode+strconv.Itoa(at), func(t *testing.T) {
				e := newMenuEnv(t, summaryOn(1))
				e.client.onKey = moveSummary
				checks := 0
				e.menu.beforeKey = func(string) {
					checks++
					if checks == at {
						switch mode {
						case "screen":
							e.client.setScreen(summaryOn(1))
						case "authority":
							e.hosts.bump()
						case "run":
							exec(t, e.store, "UPDATE runs SET state='exited' WHERE id='r'")
						}
					}
				}
				if ok, err := e.menu.AcceptIfShown(testCtx, e.run); ok || !isPending(err) {
					t.Fatalf("accepted=%v err=%v", ok, err)
				}
				want := [][]string{{"down"}}
				if at == 3 {
					want = append(want, []string{"down"})
				}
				if !reflect.DeepEqual(e.client.keys, want) {
					t.Fatal(e.client.keys)
				}
			})
		}
	}
}
