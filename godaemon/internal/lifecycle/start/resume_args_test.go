package start

import (
	"context"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestPermissionArgsFollowAutoApprove(t *testing.T) {
	for _, c := range []struct {
		kind string
		auto bool
		want []string
	}{
		{"codex", true, []string{"--yolo"}},
		{"codex", false, []string{"-c", `sandbox_mode="workspace-write"`}},
		{"claude", true, []string{"--dangerously-skip-permissions"}},
		{"grok", true, []string{"--always-approve"}},
		{"claude", false, []string{}},
		{"grok", false, []string{}},
		{"gemini", true, []string{}},
	} {
		if got := setup.PermissionArgs(c.kind, c.auto, false); !slices.Equal(got, c.want) {
			t.Fatalf("%s auto=%v: %q", c.kind, c.auto, got)
		}
	}
}

func endActiveRun(e *env, bot string) {
	e.exec("UPDATE runs SET state='exited', ended_at=? WHERE bot_id=? AND state IN ('starting','running','stopping')", db.Now(), bot)
}

func hasPair(args []string, a, b string) int {
	n := 0
	for i := 0; i+1 < len(args); i++ {
		if args[i] == a && args[i+1] == b {
			n++
		}
	}
	return n
}

func countArg(args []string, a string) int {
	n := 0
	for _, x := range args {
		if x == a {
			n++
		}
	}
	return n
}

func codexPaneGuarded(t *testing.T, args []string, what string) {
	t.Helper()
	if !slices.Contains(args, "--no-daemon") || !slices.Contains(args, "--no-alt-screen") ||
		hasPair(args, "-c", "tui.show_tooltips=false") != 1 || hasPair(args, "-c", "allow_login_shell=false") != 1 {
		t.Fatalf("%s: %q", what, args)
	}
}

func TestCodexStartUsesAnInlineTuiAndItsOwnAppServer(t *testing.T) {
	l := newLaunchEnv(t, "")
	e := l.env
	bot := e.bot("codex", "codex")
	e.exec("UPDATE bots SET identity=NULL, model='gpt-5.6-sol', auto_approve=1 WHERE id=?", bot.ID)
	l.f.injected = setup.PermissionArgs("codex", true, false)
	if _, err := e.svc.StartBot(context.Background(), bot.ID); err != nil {
		t.Fatal(err)
	}
	args := lastStartArgs(e)
	codexPaneGuarded(t, args, "fresh")
	if !slices.Contains(args, "--yolo") {
		t.Fatalf("auto-approve args are kept: %q", args)
	}
	endActiveRun(e, bot.ID)
	stoppedRun(e, bot.ID, sp("codex-previous"))
	if _, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true}); err != nil {
		t.Fatal(err)
	}
	args = lastStartArgs(e)
	if len(args) < 2 || args[0] != "resume" || args[1] != "codex-previous" {
		t.Fatalf("resume head: %q", args)
	}
	codexPaneGuarded(t, args, "resumed")
}

func TestCodexResumeAndForkPinPermissionsToAutoApprove(t *testing.T) {
	l := newLaunchEnv(t, "")
	e := l.env
	bot := e.bot("codex", "codex")
	e.exec("UPDATE bots SET identity=NULL, model='gpt-5.6-sol' WHERE id=?", bot.ID)
	stoppedRun(e, bot.ID, sp("codex-previous"))
	for _, auto := range []int{1, 0} {
		e.exec("UPDATE bots SET auto_approve=? WHERE id=?", auto, bot.ID)
		l.f.injected = setup.PermissionArgs("codex", auto == 1, false)
		cases := []struct {
			opts ports.StartOpts
			head [2]string
		}{
			{ports.StartOpts{ResumeNative: true}, [2]string{"resume", "codex-previous"}},
			{ports.StartOpts{ForkSession: sp("codex-source")}, [2]string{"fork", "codex-source"}},
		}
		for _, c := range cases {
			if _, err := e.svc.StartBotWith(context.Background(), bot.ID, c.opts); err != nil {
				t.Fatal(auto, c.head, err)
			}
			args := lastStartArgs(e)
			endActiveRun(e, bot.ID)
			if len(args) < 2 || args[0] != c.head[0] || args[1] != c.head[1] {
				t.Fatalf("auto=%d head: %q", auto, args)
			}
			yolo, pinned := countArg(args, "--yolo"), hasPair(args, "-c", `sandbox_mode="workspace-write"`)
			if slices.Contains(args, "--approve-for-me") {
				t.Fatalf("codex resume/fork must not depend on --approve-for-me carryover (#2466): %q", args)
			}
			if auto == 0 && (yolo != 0 || pinned != 1) {
				t.Fatalf("auto_approve=0 pins a non-yolo sandbox: %q", args)
			}
			if auto == 1 && (yolo != 1 || pinned != 0) {
				t.Fatalf("auto_approve=1 stays yolo: %q", args)
			}
		}
	}
}

func TestExcludeDynamicSystemPromptIsOnByDefaultAndFollowsTheConfig(t *testing.T) {
	e := newEnv(t, "")
	e.sw.flags.ClaudeExcludeDynamic = true
	on := e.bot("exclude-dyn-on", "claude")
	if _, err := e.svc.StartBot(context.Background(), on.ID); err != nil {
		t.Fatal(err)
	}
	if args := lastStartArgs(e); countArg(args, "--exclude-dynamic-system-prompt-sections") != 1 {
		t.Fatalf("on: %q", args)
	}
	e.sw.flags.ClaudeExcludeDynamic = false
	off := e.bot("exclude-dyn-off", "claude")
	if _, err := e.svc.StartBot(context.Background(), off.ID); err != nil {
		t.Fatal(err)
	}
	if args := lastStartArgs(e); slices.Contains(args, "--exclude-dynamic-system-prompt-sections") {
		t.Fatalf("off: %q", args)
	}
}

func TestExcludeDynamicSystemPromptIsCarriedOnceOnTheResumePath(t *testing.T) {
	e := newEnv(t, "")
	e.sw.flags.ClaudeExcludeDynamic = true
	bot := e.bot("exclude-dyn-resume", "claude")
	stoppedRun(e, bot.ID, sp("native-previous"))
	if _, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true}); err != nil {
		t.Fatal(err)
	}
	args := lastStartArgs(e)
	if !slices.Contains(args, "--resume") || countArg(args, "--exclude-dynamic-system-prompt-sections") != 1 {
		t.Fatalf("%q", args)
	}
}

func TestAGrokBotSetToMediumTakesItsEffortFromTheLaunchArgument(t *testing.T) {
	for _, c := range []struct {
		effort any
		want   []string
	}{{"medium", []string{"medium"}}, {nil, nil}} {
		l := newLaunchEnv(t, "")
		bot := l.kindBot("g-effort", "grok", "model='grok-4.6', effort=?", c.effort)
		l.mustStart(bot)
		args := l.lastArgs()
		if c.want == nil {
			if slices.Contains(args, "--reasoning-effort") {
				t.Fatalf("no effort set: %q", args)
			}
		} else if hasPair(args, "--reasoning-effort", c.want[0]) != 1 {
			t.Fatalf("effort argument: %q", args)
		}
		got := l.values("SELECT COALESCE(runtime_effort,'') FROM runs WHERE bot_id=? AND state IN ('starting','running')", bot.ID)
		want := ""
		if c.want != nil {
			want = c.want[0]
		}
		if len(got) != 1 || got[0] != want {
			t.Fatalf("runtime_effort = %q", got)
		}
	}
}

func TestGrokForkStartUsesForkFlagOnlyOnACliThatHasIt(t *testing.T) {
	for _, c := range []struct {
		version string
		want    []string
	}{
		{"grok 1.0.113 (73cb19915d32) [stable]\n", []string{"--fork", "grok-source"}},
		{"grok 1.0.104 (c886b8920efa) [stable]\n", []string{"--resume", "grok-source", "--fork-session"}},
		{"", []string{"--resume", "grok-source", "--fork-session"}},
	} {
		l := newLaunchEnv(t, "")
		e := l.env
		bot := e.bot("grok", "grok")
		e.sw.stdout = c.version
		if _, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{ForkSession: sp("grok-source")}); err != nil {
			t.Fatal(c.version, err)
		}
		args := lastStartArgs(e)
		if !slices.Equal(args[len(args)-len(c.want):], c.want) {
			t.Fatalf("%q: %q", c.version, args)
		}
	}
}
