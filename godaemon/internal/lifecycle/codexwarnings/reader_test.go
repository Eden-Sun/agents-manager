package codexwarnings

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
)

const (
	rule = "──────────────────────────────────────────────────────────"
	idle = "\n" + rule + "\n› \n" + rule + "\n  gpt-6 high · ~/p\n  ← for agents                  ⚠ 2 warnings · f2 to view\n"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

var (
	landlock  = "`[features].use_legacy_landlock` is deprecated and will be removed soon.\nRemove this setting to stop opting into the legacy Linux sandbox behavior."
	websearch = "`[features].web_search_request` is deprecated because web search is enabled by default.\nSet `web_search` to `\"live\"`, `\"indexed\"`, `\"cached\"`, or `\"disabled\"` at the top level (or under a profile) in config.toml if you want to override it."
)

func TestTheRealPagesAreRejoinedToTheirText(t *testing.T) {
	for i, c := range []struct{ file, want string }{{"page1-58.txt", landlock}, {"page2-58.txt", websearch}} {
		p, ok := parsePage(fixture(t, c.file))
		if !ok || p.index != i+1 || p.total != 2 {
			t.Fatal(c.file, p, ok)
		}
		if got := joinWrapped(p.body, 54); got != c.want {
			t.Fatalf("%s: %q", c.file, got)
		}
	}
	if n, ok := idleScreen(fixture(t, "idle-58.ansi")); !ok || n != 2 {
		t.Fatal("the real idle screen", n, ok)
	}
	if got := screenWidth(fixture(t, "idle-58.ansi")); got != 58 {
		t.Fatal("width", got)
	}
}

func TestAWordSplitAcrossRowsIsGluedBack(t *testing.T) {
	got := joinWrapped([]string{"`[features].use_legacy_lan", "dlock` is deprecated and", "will be removed soon."}, 26)
	if got != "`[features].use_legacy_landlock` is deprecated and will be removed soon." {
		t.Fatalf("%q", got)
	}
}

func TestAQuotedPageAboveTheComposerIsNoPage(t *testing.T) {
	if _, ok := parsePage("  Warnings · 1 of 1 · Startup\n\n  text\n\n  k keep & next · esc dismiss & close\n" + idle); ok {
		t.Fatal("k would be typed into the composer")
	}
}

type fakePane struct {
	entries   [][]string
	open      bool
	at, top   int
	keys      []string
	stuck     bool
	before    string
	onKey     func(string)
	dismissed bool
}

const rows = 4

func (f *fakePane) Styled(context.Context) (string, error) {
	if !f.open {
		if f.before != "" {
			return f.before, nil
		}
		return idle, nil
	}
	body := f.entries[f.at][f.top:]
	body = body[:min(len(body), rows)]
	for len(body) < rows {
		body = append(slices.Clone(body), "")
	}
	out := "  Warnings · " + strconv.Itoa(f.at+1) + " of " + strconv.Itoa(len(f.entries)) + " · Startup\n\n"
	for _, l := range body {
		out += "  " + l + "\n"
	}
	return out + "\n  k keep & next · esc dismiss & close\n", nil
}

func (f *fakePane) Key(_ context.Context, key string) error {
	f.keys = append(f.keys, key)
	if f.onKey != nil {
		f.onKey(key)
	}
	switch {
	case key == "f2":
		f.open, f.at, f.top = true, 0, 0
	case !f.open:
		return errors.New("a key into the composer: " + key)
	case key == "down":
		f.top = min(f.top+1, max(len(f.entries[f.at])-rows, 0))
	case key == "k" && f.stuck:
	case key == "k" && f.at+1 < len(f.entries):
		f.at, f.top = f.at+1, 0
	case key == "k":
		f.open = false
	case key == "escape":
		f.dismissed = true
		f.open = f.stuck
	default:
		return errors.New("unexpected key " + key)
	}
	return nil
}

func newReader() *Reader {
	return &Reader{Sleep: func(context.Context, time.Duration) error { return nil }}
}

func TestEveryEntryIsReadAndKeptWithoutEscape(t *testing.T) {
	long := []string{"one", "two", "three", "four", "five", "six"}
	f := &fakePane{entries: [][]string{long, {"Heads up, you have less than 5% of your 5h limit", "left. Run /status for a breakdown."}}}
	got, err := newReader().Read(context.Background(), f, "b", "r")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"one\ntwo\nthree\nfour\nfive\nsix", "Heads up, you have less than 5% of your 5h limit left. Run /status for a breakdown."}
	if !slices.Equal(got, want) || f.open || f.dismissed || slices.Contains(f.keys, "escape") {
		t.Fatalf("%q open=%v keys=%v", got, f.open, f.keys)
	}
}

func TestOneAttemptPerCountChange(t *testing.T) {
	r, f := newReader(), &fakePane{entries: [][]string{{"a"}, {"b"}}}
	if !r.Due("b", "r", 2) {
		t.Fatal("a new count is due")
	}
	if _, err := r.Read(context.Background(), f, "b", "r"); err != nil {
		t.Fatal(err)
	}
	sent := len(f.keys)
	if r.Due("b", "r", 2) {
		t.Fatal("same count")
	}
	if _, err := r.Read(context.Background(), f, "b", "r"); !errors.Is(err, ErrNotReady) || len(f.keys) != sent {
		t.Fatal("a queued second read must not press F2", err, f.keys)
	}
	if !r.Due("b", "r", 3) || r.Due("b", "r", 1) || !r.Due("b", "r", 2) || !r.Due("b", "r2", 1) {
		t.Fatal("a rise, or a new run, is due again")
	}
}

func TestNothingIsPressedUnlessTheComposerIsIdleAndEmpty(t *testing.T) {
	for name, screen := range map[string]string{
		"typed":       strings.Replace(idle, "› ", "› half a sentence", 1),
		"working":     "• Working (1s • esc to interrupt)\n" + idle,
		"no warnings": strings.Replace(idle, "⚠ 2 warnings · f2 to view", "", 1),
		"dialog":      "  Approaching rate limits\n\n› 1. Switch\n  2. Keep\n\n  enter select · esc back\n",
	} {
		f := &fakePane{before: screen}
		if _, err := newReader().Read(context.Background(), f, "b", "r"); !errors.Is(err, ErrNotReady) || len(f.keys) != 0 {
			t.Fatal(name, err, f.keys)
		}
	}
}

func TestAPageThatDoesNotCloseGetsOneEscapeAndAnError(t *testing.T) {
	f := &fakePane{entries: [][]string{{"a"}, {"b"}}, stuck: true}
	_, err := newReader().Read(context.Background(), f, "b", "r")
	if !errors.Is(err, errStuck) {
		t.Fatal(err)
	}
	escapes := 0
	for _, k := range f.keys {
		if k == "escape" {
			escapes++
		}
		if k != "f2" && k != "k" && k != "escape" {
			t.Fatal("key", k)
		}
	}
	if escapes != 1 || len(f.keys) > 8 {
		t.Fatal(f.keys)
	}
}

func TestADeliveryArrivingDuringTheReadWaitsForTheComposer(t *testing.T) {
	locks := appstate.NewBotLocks()
	f := &fakePane{entries: [][]string{{"a"}, {"b"}}}
	delivered := make(chan bool, 1)
	f.onKey = func(key string) {
		if key != "f2" {
			return
		}
		go func() {
			guard, err := locks.LockBot(context.Background(), "b")
			if err == nil {
				defer guard.Unlock()
			}
			delivered <- err == nil && !f.open
		}()
		time.Sleep(20 * time.Millisecond)
	}
	var stored []string
	err := newReader().Run(context.Background(), "b", "r", Session{
		TryLock: func() (func(), bool) {
			g, ok := locks.TryLockBot("b")
			if !ok {
				return nil, false
			}
			return g.Unlock, true
		},
		Target: func(context.Context) (Pane, bool) { return f, true },
		Store: func(_ context.Context, e []string) error {
			stored = e
			return nil
		},
	})
	if err != nil || len(stored) != 2 {
		t.Fatal(err, stored)
	}
	if !<-delivered {
		t.Fatal("the delivery got the pane while the page was open")
	}
}
