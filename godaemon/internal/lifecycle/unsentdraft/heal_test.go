package unsentdraft

import (
	"slices"
	"strconv"
	"testing"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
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
