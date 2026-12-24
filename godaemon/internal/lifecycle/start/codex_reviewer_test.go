package start

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const reviewerPin = `approvals_reviewer="user"`

func TestTheReviewerPinNeedsACodexThatDefaultsToAutoReview(t *testing.T) {
	manual := db.Bot{Kind: "codex"}
	base := []string{"-c", `sandbox_mode="workspace-write"`, "-p", "am-bot-01"}
	for _, v := range []string{"codex-cli 0.180.0", "codex-cli 0.181.0-alpha.15", "codex-cli 1.0.0", "0.180.2"} {
		eq(t, codexReviewerPinArgs(manual, base, v), []string{"-c", reviewerPin})
	}
	for _, v := range []string{"codex-cli 0.179.9", "codex-cli 0.164.0", "", "codex: command not found", "codex-cli unknown"} {
		if got := codexReviewerPinArgs(manual, base, v); len(got) != 0 {
			t.Fatalf("%q must not get a key it may reject: %q", v, got)
		}
	}
}

func TestTheReviewerPinLeavesAutoApproveOtherKindsAndExplicitChoicesAlone(t *testing.T) {
	const v = "codex-cli 0.180.0"
	if got := codexReviewerPinArgs(db.Bot{Kind: "codex", AutoApprove: 1}, []string{"--yolo"}, v); len(got) != 0 {
		t.Fatal(got)
	}
	if got := codexReviewerPinArgs(db.Bot{Kind: "claude"}, nil, v); len(got) != 0 {
		t.Fatal(got)
	}
	for _, own := range [][]string{
		{"-c", `approvals_reviewer="auto_review"`},
		{"--config", "approvals_reviewer=guardian_subagent"},
		{"--config=approvals_reviewer=user"},
		{"--approve-for-me"},
		{"--yolo"},
		{"--dangerously-bypass-approvals-and-sandbox"},
	} {
		if got := codexReviewerPinArgs(db.Bot{Kind: "codex"}, own, v); len(got) != 0 {
			t.Fatalf("%q is the user's own choice: %q", own, got)
		}
	}
}

func TestCodexStartResumeAndForkPinTheReviewerOnlyWithoutAutoApprove(t *testing.T) {
	l := newLaunchEnv(t, "")
	e := l.env
	e.sw.stdout = "codex-cli 0.180.0\n"
	bot := e.bot("codex", "codex")
	e.exec("UPDATE bots SET identity=NULL, model='gpt-5.6-sol' WHERE id=?", bot.ID)
	stoppedRun(e, bot.ID, sp("codex-previous"))
	for _, auto := range []int{0, 1} {
		e.exec("UPDATE bots SET auto_approve=? WHERE id=?", auto, bot.ID)
		l.f.injected = setup.PermissionArgs("codex", auto == 1, false)
		for _, opts := range []ports.StartOpts{{}, {ResumeNative: true}, {ForkSession: sp("codex-source")}} {
			if _, err := e.svc.StartBotWith(context.Background(), bot.ID, opts); err != nil {
				t.Fatal(auto, opts, err)
			}
			args := lastStartArgs(e)
			endActiveRun(e, bot.ID)
			if got, want := hasPair(args, "-c", reviewerPin), 1-auto; got != want {
				t.Fatalf("auto=%d opts=%+v: pin count %d, want %d: %q", auto, opts, got, want, args)
			}
		}
	}
	e.exec("UPDATE bots SET auto_approve=0, args_json=? WHERE id=?", `["-c","approvals_reviewer=\"auto_review\""]`, bot.ID)
	l.f.injected = setup.PermissionArgs("codex", false, false)
	if _, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true}); err != nil {
		t.Fatal(err)
	}
	if args := lastStartArgs(e); hasPair(args, "-c", reviewerPin) != 0 || hasPair(args, "-c", `approvals_reviewer="auto_review"`) != 1 {
		t.Fatalf("the bot's own reviewer must stand alone: %q", args)
	}
	endActiveRun(e, bot.ID)
	e.exec("UPDATE bots SET args_json='[]' WHERE id=?", bot.ID)
	e.sw.stdout = "codex-cli 0.179.0\n"
	if _, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{}); err != nil {
		t.Fatal(err)
	}
	if args := lastStartArgs(e); hasPair(args, "-c", reviewerPin) != 0 {
		t.Fatalf("an older codex must not be handed the key: %q", args)
	}
}

func TestACodexChildRestartPinsTheReviewerOnlyWithoutAutoApprove(t *testing.T) {
	for _, c := range []struct {
		auto    int
		version string
		want    int
	}{{0, "codex-cli 0.180.0", 1}, {1, "codex-cli 0.180.0", 0}, {0, "codex-cli 0.179.0", 0}, {0, "", 0}} {
		e := newEnv(t, "")
		e.autoClock()
		e.sw.stdout = c.version
		kid, _ := e.botWithRun("child", "codex", "idle")
		e.exec("UPDATE bots SET auto_approve=? WHERE id=?", c.auto, kid.ID)
		e.endedRunWithSession(kid.ID, "sid-kid")
		if _, err := e.svc.RestartChildInPane(context.Background(), kid.ID); err != nil {
			t.Fatal(err)
		}
		if args := lastStartArgs(e); hasPair(args, "-c", reviewerPin) != c.want {
			t.Fatalf("%+v: %q", c, args)
		}
	}
}
