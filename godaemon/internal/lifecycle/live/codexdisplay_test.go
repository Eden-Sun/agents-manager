package live

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
)

const (
	displayChanged = "• Model changed to gpt-6.3-astra xhigh standard for this session only"
	displayFooter  = "  GPT-6.3 Astra xhigh · ~/project/agents-manager · thread title"
)

func TestTheStatusLineMayNameTheModelByItsDisplayName(t *testing.T) {
	for row, want := range map[string]CodexRuntime{
		displayFooter: {Model: "gpt-6.3-astra", Effort: "xhigh"},
		"  GPT-6.3 Astra xhigh fast · /tmp/work":        {Model: "gpt-6.3-astra", Effort: "xhigh", Fast: true},
		"  GPT-5.6 Luna low · ~/work":                   {Model: "gpt-5.6-luna", Effort: "low"},
		"  GPT-6.1-Sol high · ~/work · Context 3% used": {Model: "gpt-6.1-sol", Effort: "high"},
		"  gpt-6-astra high · ~/work · Context 3% used": {Model: "gpt-6-astra", Effort: "high"},
	} {
		got, ok := ParseStatusLine("› Ask Codex to do anything\n\n" + row + "\n  ← for agents · ? for shortcuts\n")
		if !ok || got != want {
			t.Fatalf("%q: got %+v ok=%v, want %+v", row, got, ok, want)
		}
	}
	if _, ok := ParseStatusLine("  GPT-6.3 Astra xhigh · is what the reply said\n"); ok {
		t.Fatal("prose is not a status line")
	}
}

func TestAOneLineChangeReadBackFromADisplayNameFooterNeedsNoRestart(t *testing.T) {
	before := "  GPT-6.3 Astra medium · ~/project/agents-manager · thread title"
	after := "  " + displayChanged + "\n" + oneshotIdle(t, displayFooter)
	d := runOneshot(t, Settings{Model: "gpt-6.3-astra", Effort: "xhigh"}, []string{"effort"}, "0.180.0", "", before, after)
	if d.err != nil || d.res != (CodexRuntime{Model: "gpt-6.3-astra", Effort: "xhigh"}) {
		t.Fatalf("res=%+v err=%v", d.res, d.err)
	}
}

func TestAScreenThatShowsThePendingSettingsClearsTheRestartMark(t *testing.T) {
	for name, c := range map[string]struct {
		before string
		change string
		clears bool
	}{
		"effort only":             {"", "effort='xhigh'", true},
		"persona too":             {"", "effort='xhigh', persona='new'", false},
		"effort not shown":        {"", "effort='max'", false},
		"effort to default":       {"", "effort=NULL", false},
		"model with effort unset": {"model='gpt-6-sol', effort=NULL", "model='gpt-6.3-astra'", false},
	} {
		t.Run(name, func(t *testing.T) {
			rt, store, emit := newRuntime(t, runtimeSeed)
			ctx := context.Background()
			setBot(t, store, "user", "gpt-6.3-astra", "medium", 0)
			setRun(t, store, "gpt-6.3-astra", "medium", 0)
			if c.before != "" {
				runtimeExec(t, store, "UPDATE bots SET "+c.before+" WHERE id='b'")
				setRun(t, store, "gpt-6-sol", "medium", 0)
			}
			bot, err := fetchBot(ctx, store, "b")
			if err != nil {
				t.Fatal(err)
			}
			runtimeExec(t, store, "UPDATE runs SET launch_rev=? WHERE id='r'", launchrev.Of(*bot))
			runtimeExec(t, store, "UPDATE bots SET "+c.change+" WHERE id='b'")
			if !rt.CorrectRuntimeFromScreen(ctx, "r", displayFooter+"\n") {
				t.Fatal("the screen must correct the runtime")
			}
			if bot, err = fetchBot(ctx, store, "b"); err != nil {
				t.Fatal(err)
			}
			run, err := fetchRun(ctx, store, "r")
			if err != nil {
				t.Fatal(err)
			}
			stale := launchrev.IsStale(*bot, *run)
			if stale == c.clears {
				t.Fatalf("stale = %v", stale)
			}
			if c.clears && len(emit.changed) != 1 {
				t.Fatalf("changed = %v", emit.changed)
			}
		})
	}
}
