package start

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func TestMuseClaudeLaunchesTheClaudeCLI(t *testing.T) {
	path := "/usr/bin/claude"
	if err := EnsureKindInstalled(context.Background(), &probe{found: &path}, "local", kinds.MuseClaude); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, "")
	bot := e.bot("alfa", kinds.MuseClaude)
	if _, err := e.svc.StartBot(context.Background(), bot.ID); err != nil {
		t.Fatal(err)
	}
	started := e.sw.herdr.callsTo("agent.start")
	if len(started) != 1 || started[0]["kind"] != "claude" {
		t.Fatalf("agent.start = %v", started)
	}
}

func TestMuseClaudeReattachesToItsOwnSurvivingClaudeProcess(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("alfa", kinds.MuseClaude)
	name := e.AgentName("proj", bot.ID)
	e.sw.herdr.occupy(name, "pane-alive", "term-1", "claude", "child-session")
	endedRun(e, bot, "pane-alive", "term-1", "parent-session", name, nil)
	e.sw.herdr.failNext["agent.start"] = &herdr.HerdrError{Code: "agent_name_taken", Message: "taken"}
	if _, err := e.svc.StartBot(context.Background(), bot.ID); err != nil {
		t.Fatal(err)
	}
	if run := e.activeRun(bot.ID); str(run.PaneID) != "pane-alive" {
		t.Fatalf("pane = %q", str(run.PaneID))
	}
}

func TestMuseClaudeGetsTheSameLaunchFlagsAsClaude(t *testing.T) {
	flags := func(kind string) []string {
		e := newLaunchEnv(t, "")
		e.mustStart(e.kindBot("alfa", kind, "persona=?, effort='high'", "PERSONA"))
		var out []string
		for _, a := range e.lastArgs() {
			if strings.HasPrefix(a, "-") {
				out = append(out, a)
			}
		}
		return out
	}
	native, meta := flags("claude"), flags(kinds.MuseClaude)
	if !slices.Contains(native, "--append-system-prompt-file") || !slices.Equal(native, meta) {
		t.Fatalf("claude = %q, muse-claude = %q", native, meta)
	}
}
