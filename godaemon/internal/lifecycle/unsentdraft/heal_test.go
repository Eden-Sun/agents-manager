package unsentdraft

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (f *fixture) heal() {
	f.t.Helper()
	if err := f.c.HealFailedPaste(f.ctx, f.run(), f.turn()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) clearKeys() int {
	f.t.Helper()
	f.pane.mu.Lock()
	defer f.pane.mu.Unlock()
	n := 0
	for _, k := range f.pane.keys {
		if slices.Equal(k, []string{"ctrl+c"}) {
			n++
		}
	}
	return n
}

func failedRelayTurn(f *fixture) {
	f.exec("UPDATE turns SET status='failed', queue_class='relay' WHERE id='t'")
}

func TestHealClearsOwnMatchedPasteOnceAndLeavesTheBoxEmpty(t *testing.T) {
	f := newFixture(t, []string{prompt}, false)
	failedRelayTurn(f)
	f.heal()
	want(t, f.clearKeys(), 1, "ctrl+c pressed once")
	want(t, len(f.pane.composer), 0, "box cleared")
	if got := composer.BoxStateFor("codex", f.pane.render()); got != composer.BoxEmpty {
		t.Fatalf("next delivery gate: box state=%v want Empty", got)
	}
	f.heal()
	want(t, f.clearKeys(), 1, "second sweep does not clear again")
}

func TestHealClearsFoldedPasteWithTheSentCharCount(t *testing.T) {
	folded := "[Pasted Content " + strconv.Itoa(utf8.RuneCountInString(prompt)) + " chars]"
	f := newFixture(t, []string{folded}, false)
	failedRelayTurn(f)
	f.heal()
	want(t, f.clearKeys(), 1, "folded own paste cleared")
	want(t, len(f.pane.composer), 0, "box cleared")
}

func TestHealLeavesAFoldedPasteWithAnotherCharCountAlone(t *testing.T) {
	folded := "[Pasted Content " + strconv.Itoa(utf8.RuneCountInString(prompt)+7) + " chars]"
	f := newFixture(t, []string{folded}, false)
	failedRelayTurn(f)
	f.heal()
	want(t, f.clearKeys(), 0, "no key pressed")
	want(t, len(f.pane.composer), 1, "box untouched")
}

func TestHealLeavesTheUsersOwnDraftAlone(t *testing.T) {
	f := newFixture(t, []string{"使用者自己打的草稿"}, false)
	failedRelayTurn(f)
	f.heal()
	want(t, f.clearKeys(), 0, "no key pressed")
	want(t, len(f.pane.composer), 1, "draft untouched")
}

func TestHealSkipsAHumanWebTurn(t *testing.T) {
	f := newFixture(t, []string{prompt}, false)
	f.exec("UPDATE turns SET status='failed' WHERE id='t'")
	f.heal()
	want(t, f.clearKeys(), 0, "human web message is never cleared")
	want(t, len(f.pane.composer), 1, "box untouched")
}

func TestHealSkipsATurnThatDidNotFail(t *testing.T) {
	f := newFixture(t, []string{prompt}, false)
	f.exec("UPDATE turns SET queue_class='relay' WHERE id='t'")
	f.heal()
	want(t, f.clearKeys(), 0, "in-flight turn is not healed here")
	want(t, len(f.pane.composer), 1, "box untouched")
}

func TestHealSkipsAWorkingRun(t *testing.T) {
	f := newFixture(t, []string{prompt}, false)
	failedRelayTurn(f)
	f.exec("UPDATE runs SET agent_status='working' WHERE id='r'")
	f.heal()
	want(t, f.clearKeys(), 0, "no key while working")
	want(t, len(f.pane.composer), 1, "box untouched")
}

func TestHealAttemptsOnceWhenTheBoxStaysNonEmpty(t *testing.T) {
	f := newFixture(t, []string{prompt}, false)
	f.pane.swallowClear = true
	failedRelayTurn(f)
	f.heal()
	want(t, f.clearKeys(), 1, "one clear attempt")
	want(t, len(f.pane.composer), 1, "box still holds the text")
	f.heal()
	want(t, f.clearKeys(), 1, "no retry on the next sweep")
}

func TestHealSkipsAnEmptyBox(t *testing.T) {
	f := newFixture(t, nil, false)
	failedRelayTurn(f)
	f.heal()
	want(t, f.clearKeys(), 0, "nothing to clear")
}

var museRule = strings.Repeat("─", 80)

func museIdleScreen() string {
	return "◆ Muse Code\n\n" + museRule + "\n❯ Type @ to search and insert workspace file paths\n" + museRule + "\n  muse-ember-1.1 · low\n"
}

type musePane struct {
	screen string
	keys   [][]string
}

func (p *musePane) ReadComposer(context.Context, string) (string, error) { return p.screen, nil }

func (p *musePane) SendKeys(_ context.Context, _ string, keys []string) error {
	p.keys = append(p.keys, keys)
	if slices.Equal(keys, []string{"ctrl+c"}) {
		p.screen = museIdleScreen()
	}
	return nil
}

func (p *musePane) Fence() ports.HostFence { return ports.HostFence{HostID: "local", Generation: 1} }

func (p *musePane) clears() int {
	n := 0
	for _, k := range p.keys {
		if slices.Equal(k, []string{"ctrl+c"}) {
			n++
		}
	}
	return n
}

type museHost struct{ pane *musePane }

func (h *museHost) ClientFor(context.Context, db.Run) (Client, error) { return h.pane, nil }

func (h *museHost) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	return true, fn(ctx)
}

func (h *museHost) DismissCodexCompletion(context.Context, Client, string, string, string, string) (bool, error) {
	return true, nil
}

func (h *museHost) ObserveWorking(ports.RunID)                                {}
func (h *museHost) EmitMessageAdded(context.Context, ports.BotID, db.Message) {}
func (h *museHost) EmitTurn(context.Context, ports.TurnID)                    {}
func (h *museHost) Emit(context.Context, string, map[string]any)              {}

func museFixture(t *testing.T, screen string) (*fixture, *musePane) {
	t.Helper()
	return screenFixture(t, "muse", screen)
}

func screenFixture(t *testing.T, kind, screen string) (*fixture, *musePane) {
	t.Helper()
	f := newFixture(t, nil, false)
	mp := &musePane{screen: screen}
	f.c = New(Deps{DB: f.store, Host: &museHost{pane: mp}, Echo: func(ctx context.Context, turn ports.TurnID) ([]string, error) {
		var out []string
		err := f.store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, "SELECT content FROM messages WHERE turn_id=? AND role='user'", turn)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					return err
				}
				out = append(out, s)
			}
			return rows.Err()
		})
		return out, err
	}})
	f.exec("UPDATE bots SET kind=? WHERE id='b'", kind)
	failedRelayTurn(f)
	return f, mp
}

func TestHealClearsAMuseDraftMatchingTheFailedTurn(t *testing.T) {
	screen := "◆ Muse Code\n\n" + museRule + "\n❯ " + prompt + "\n" + museRule + "\n  muse-ember-1.1 · low\n"
	f, mp := museFixture(t, screen)
	f.heal()
	want(t, mp.clears(), 1, "ctrl+c pressed once")
	want(t, mp.screen, museIdleScreen(), "box cleared")
	f.heal()
	want(t, mp.clears(), 1, "second sweep does not clear again")
}

func TestHealClearsATallMusePasteByItsVisibleTail(t *testing.T) {
	var lines []string
	for i := 1; i <= 65; i++ {
		lines = append(lines, fmt.Sprintf("dispatch line %d of the long repro paste", i))
	}
	sent := strings.Join(lines, "\n")
	screen := museRule + "\n  " + strings.Join(lines[62:], "\n  ") + "\n" + museRule + "\n  muse-ember-1.1 · low\n"
	f, mp := museFixture(t, screen)
	f.exec("UPDATE messages SET content=? WHERE id='m'", sent)
	f.heal()
	want(t, mp.clears(), 1, "tall muse paste cleared by visible tail match")
	want(t, mp.screen, museIdleScreen(), "box cleared")
}

func TestHealLeavesAMuseBoxWhoseVisibleTailDiffers(t *testing.T) {
	var lines []string
	for i := 1; i <= 65; i++ {
		lines = append(lines, fmt.Sprintf("dispatch line %d of the long repro paste", i))
	}
	sent := strings.Join(lines, "\n")
	lines[64] = "dispatch line sixty-five of the long repro paste"
	screen := museRule + "\n  " + strings.Join(lines[62:], "\n  ") + "\n" + museRule + "\n  muse-ember-1.1 · low\n"
	f, mp := museFixture(t, screen)
	f.exec("UPDATE messages SET content=? WHERE id='m'", sent)
	f.heal()
	want(t, mp.clears(), 0, "no key pressed on tail mismatch")
	want(t, mp.screen, screen, "box untouched")
}

func TestHealLeavesAMuseUsersOwnDraftAlone(t *testing.T) {
	screen := "◆ Muse Code\n\n" + museRule + "\n❯ 使用者自己打的草稿\n" + museRule + "\n  muse-ember-1.1 · low\n"
	f, mp := museFixture(t, screen)
	f.heal()
	want(t, mp.clears(), 0, "no key pressed")
	want(t, mp.screen, screen, "draft untouched")
}

func TestHealLeavesSliceDraftsAloneOnEveryKind(t *testing.T) {
	const slice = "CI 的快取"
	claudeScreen := museRule + "\n❯ " + slice + "\n" + museRule + "\n  host | cwd | HAI4.5 | 5h:99%\n"
	grokInner := " ❯ " + slice + " "
	grokPad := 60 - len([]rune(grokInner))
	grokScreen := "╭" + museRule + "╮\n│" + grokInner + strings.Repeat(" ", grokPad) + "│\n╰" + museRule + "╯\n  Enter:send\n"
	cases := []struct {
		kind   string
		screen string
	}{
		{"claude", claudeScreen},
		{"muse-claude", claudeScreen},
		{"grok", grokScreen},
	}
	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			if got := composer.BoxStateFor(c.kind, c.screen); got != composer.BoxNonEmpty {
				t.Fatalf("fixture box state=%v want NonEmpty", got)
			}
			f, mp := screenFixture(t, c.kind, c.screen)
			f.heal()
			want(t, mp.clears(), 0, "slice draft must not be cleared")
			want(t, mp.screen, c.screen, "box untouched")
		})
	}
	t.Run("codex", func(t *testing.T) {
		f := newFixture(t, []string{slice}, false)
		failedRelayTurn(f)
		f.heal()
		want(t, f.clearKeys(), 0, "slice draft must not be cleared")
		want(t, len(f.pane.composer), 1, "box untouched")
	})
	t.Run("muse", func(t *testing.T) {
		screen := museRule + "\n❯ please check\n" + museRule + "\n  muse-ember-1.1 · low\n"
		f, mp := museFixture(t, screen)
		f.exec("UPDATE messages SET content='please check the cache key and run the tests' WHERE id='m'")
		f.heal()
		want(t, mp.clears(), 0, "slice draft must not be cleared")
		want(t, mp.screen, screen, "box untouched")
	})
}

func TestHealSkipsAPaneTypedExternalTurn(t *testing.T) {
	f := newFixture(t, []string{prompt}, false)
	f.exec("UPDATE turns SET status='failed', origin='external', queue_class='user' WHERE id='t'")
	f.heal()
	want(t, f.clearKeys(), 0, "pane-typed turn is not a daemon paste")
	want(t, len(f.pane.composer), 1, "box untouched")
}

func TestHealDeclinesWhenTheScreenShowsWork(t *testing.T) {
	t.Run("muse", func(t *testing.T) {
		screen := "◈ Thinking (5s · ctrl+c to interrupt)\n" + museRule + "\n❯ " + prompt + "\n" + museRule + "\n  muse-ember-1.1 · low\n"
		f, mp := museFixture(t, screen)
		f.heal()
		want(t, mp.clears(), 0, "no press while the screen shows work")
		want(t, mp.screen, screen, "box untouched")
	})
	t.Run("claude", func(t *testing.T) {
		screen := "✻ Thinking… (12s · esc to interrupt)\n" + museRule + "\n❯ " + prompt + "\n" + museRule + "\n  host | cwd\n"
		f, mp := screenFixture(t, "claude", screen)
		f.heal()
		want(t, mp.clears(), 0, "no press while the screen shows work")
		want(t, mp.screen, screen, "box untouched")
	})
}

func TestHealDeclinesANoteAboveAPastedPromptInView(t *testing.T) {
	sent := "alpha line of the request here\nbravo line of the request here\ncharlie line of the request here\ndelta line of the request here"
	box := func(rows string) string { return museRule + "\n" + rows + "\n" + museRule + "\n  host | cwd\n" }
	whole := box("❯ my own note\n  alpha line of the request here\n  bravo line of the request here\n  charlie line of the request here\n  delta line of the request here")
	tailOnly := box("❯ my own note\n  charlie line of the request here\n  delta line of the request here")
	for _, c := range []struct {
		name   string
		kind   string
		screen string
	}{
		{"claude whole prompt below note", "claude", whole},
		{"muse-claude whole prompt below note", "muse-claude", whole},
		{"claude last two lines below note", "claude", tailOnly},
		{"muse-claude last two lines below note", "muse-claude", tailOnly},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := composer.BoxStateFor(c.kind, c.screen); got != composer.BoxNonEmpty {
				t.Fatalf("fixture box state=%v want NonEmpty", got)
			}
			f, mp := screenFixture(t, c.kind, c.screen)
			f.exec("UPDATE messages SET content=? WHERE id='m'", sent)
			f.heal()
			want(t, mp.clears(), 0, "note above a pasted prompt must not be cleared")
			want(t, mp.screen, c.screen, "box untouched")
		})
	}
	t.Run("muse whole prompt below note", func(t *testing.T) {
		screen := museRule + "\n❯ my own note\n  alpha line of the request here\n  bravo line of the request here\n  charlie line of the request here\n  delta line of the request here\n" + museRule + "\n  muse-ember-1.1 · low\n"
		f, mp := museFixture(t, screen)
		f.exec("UPDATE messages SET content=? WHERE id='m'", sent)
		f.heal()
		want(t, mp.clears(), 0, "note above a pasted prompt must not be cleared")
		want(t, mp.screen, screen, "box untouched")
	})
}

func TestHealClearsATallClaudeBoxByItsTailWhenTheStartIsOutOfView(t *testing.T) {
	sent := "alpha line of the request here\nbravo line of the request here\ncharlie line of the request here\ndelta line of the request here"
	screen := "transcript filler row\n  charlie line of the request here\n  delta line of the request here\n" + museRule + "\n  host | cwd\n"
	f, mp := screenFixture(t, "claude", screen)
	f.exec("UPDATE messages SET content=? WHERE id='m'", sent)
	f.heal()
	want(t, mp.clears(), 1, "tall box tail healed when the start is out of view")
	want(t, mp.screen, museIdleScreen(), "box cleared")
}

func TestHealDeclinesWhenAClaudeDialogIsOpen(t *testing.T) {
	sent := "alpha line of the request here\nbravo line of the request here\ncharlie line of the request here\ndelta line of the request here"
	fixtureBytes, err := os.ReadFile("../tuiprompts/testdata/claude-2.1.281-dangerous-rm.txt")
	if err != nil {
		t.Fatal(err)
	}
	screen := strings.TrimRight(string(fixtureBytes), "\n") + "\n  charlie line of the request here\n  delta line of the request here\n" + museRule + "\n  host | cwd\n"
	if !composer.TallBoxHoldsTail("claude", screen, sent) {
		t.Fatal("precondition: the prompt tail above the bottom rule must match")
	}
	if !claudeDialogOpen(screen) {
		t.Fatal("precondition: the dangerous-rm dialog must be recognized")
	}
	f, mp := screenFixture(t, "claude", screen)
	f.exec("UPDATE messages SET content=? WHERE id='m'", sent)
	f.heal()
	want(t, mp.clears(), 0, "no press while a dialog is open")
	want(t, mp.screen, screen, "screen untouched")
}

func TestHealMemoryEvictsOnlyTheOldestTurn(t *testing.T) {
	c := New(Deps{})
	for i := 0; i < 300; i++ {
		c.markHealed(fmt.Sprintf("t%03d", i))
	}
	if c.healedTurn("t000") || c.healedTurn("t043") {
		t.Fatal("oldest attempts evicted one by one")
	}
	if !c.healedTurn("t044") || !c.healedTurn("t299") {
		t.Fatal("recent attempts retained")
	}
	if len(c.healed) != healedMax {
		t.Fatalf("healed size=%d want %d", len(c.healed), healedMax)
	}
}
