package start

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const phoneLoginKey = "CLAUDE_SECURESTORAGE_CONFIG_DIR"

func TestPhoneModeChangesOnlyTheRunItStarts(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.injected = []string{"--dangerously-skip-permissions", "--settings", "/s.json"}
	bot := e.kindBot("phone", "claude", "auto_approve=1, args_json=?", `["--permission-mode","auto","--permission-mode=plan","--verbose"]`)
	launched := ""
	phone := ports.StartOpts{Phone: &ports.PhoneLaunch{Env: map[string]string{phoneLoginKey: "/voice"}, Launching: func(run ports.RunID) error {
		launched = run
		return nil
	}}}
	run, err := e.svc.StartBotWith(context.Background(), bot.ID, phone)
	if err != nil || launched != run {
		t.Fatalf("%v: recorded %q, started %q", err, launched, run)
	}
	args, env := e.lastArgs(), e.lastPlan().Env
	modes := 0
	for i, a := range args {
		if strings.HasPrefix(a, "--permission-mode") {
			modes++
			if a != "--permission-mode" || args[i+1] != "manual" {
				t.Fatalf("not manual: %v", args)
			}
		}
	}
	if modes != 1 || slices.Contains(args, "--dangerously-skip-permissions") || !slices.Contains(args, "--verbose") || !slices.Contains(args, "/s.json") {
		t.Fatalf("%v", args)
	}
	if env[phoneLoginKey] != "/voice" {
		t.Fatalf("%v", env)
	}
	if raw, err := json.Marshal(phone); err != nil || strings.Contains(string(raw), "voice") {
		t.Fatalf("the restart record would carry phone mode into recovery: %s %v", raw, err)
	}
	e.exec("UPDATE runs SET state='exited' WHERE id=?", run)
	e.mustStart(bot)
	args, env = e.lastArgs(), e.lastPlan().Env
	if _, left := env[phoneLoginKey]; left || slices.Contains(args, "manual") || !slices.Contains(args, "--dangerously-skip-permissions") {
		t.Fatalf("the next run inherited phone mode: %v %v", env, args)
	}
}

func TestABotComesBackInTheModeItHadBeforeTheCall(t *testing.T) {
	const bypass, allow = "--dangerously-skip-permissions", "--allow-dangerously-skip-permissions"
	for _, c := range []struct {
		name, args, own, want string
	}{
		{"not from a call", "--verbose", "", "--verbose"},
		{"bypass by its own setting", bypass + " --verbose", "bypassPermissions", bypass + " --verbose"},
		{"no setting, was in manual", "--verbose", "manual", "--permission-mode manual --verbose"},
		{"no setting, was in auto", "--verbose", "auto", "--permission-mode auto --verbose"},
		{"moved from bypass to plan before the call", bypass + " --verbose", "plan", allow + " --permission-mode plan --verbose"},
		{"moved to bypass before the call", allow + " --permission-mode plan", "bypassPermissions", allow + " --permission-mode bypassPermissions"},
		{"its own mode argument is replaced", "--permission-mode auto --verbose --permission-mode=plan", "acceptEdits", "--permission-mode acceptEdits --verbose"},
	} {
		if got := strings.Join(ownModeArgs(strings.Fields(c.args), c.own), " "); got != c.want {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

func TestEveryStartOnAConversationFromACallAsksForItsOwnMode(t *testing.T) {
	l := newLaunchEnv(t, "")
	e := l.env
	source, other := e.bot("called", "claude"), e.bot("forked", "claude")
	stoppedRun(e, source.ID, sp("sid-call"))
	e.exec("UPDATE runs SET transcript_path='/home/u/.claude/projects/p/sid-call.jsonl' WHERE bot_id=?", source.ID)
	var asked []string
	e.svc.d.OwnMode = func(_ context.Context, bot ports.BotID, session string) string {
		asked = append(asked, bot+" "+session)
		return "plan"
	}
	call := &ports.PhoneLaunch{Launching: func(ports.RunID) error { return nil }}
	for _, c := range []struct {
		name string
		bot  string
		opts ports.StartOpts
		own  bool
	}{
		{"resumed by a normal start", source.ID, ports.StartOpts{ResumeNative: true}, true},
		{"forked by another bot", other.ID, ports.StartOpts{ForkSession: sp("sid-call"), ForkSourceBot: &source.ID}, true},
		{"a new conversation", source.ID, ports.StartOpts{}, false},
		{"a call", source.ID, ports.StartOpts{ResumeNative: true, ResumeSession: sp("sid-call"), Phone: call}, false},
	} {
		asked = nil
		if _, err := e.svc.StartBotWith(context.Background(), c.bot, c.opts); err != nil {
			t.Fatal(c.name, err)
		}
		args := lastStartArgs(e)
		endActiveRun(e, c.bot)
		if got := hasPair(args, "--permission-mode", "plan") == 1; got != c.own || (len(asked) == 1) != c.own || (c.own && asked[0] != source.ID+" sid-call") {
			t.Errorf("%s: %q, asked %v", c.name, args, asked)
		}
	}
}

func TestAPhoneRunThatCannotBeRecordedIsNotLaunched(t *testing.T) {
	e := newLaunchEnv(t, "")
	bot := e.kindBot("phone", "claude", "")
	_, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{Phone: &ports.PhoneLaunch{Launching: func(ports.RunID) error { return errors.New("disk full") }}})
	if err == nil || len(e.startedArgs()) != 0 {
		t.Fatalf("%v %v", err, e.startedArgs())
	}
}

func TestNothingElseStartsABotThatIsLeavingPhoneMode(t *testing.T) {
	e := newLaunchEnv(t, "")
	bot := e.kindBot("phone", "claude", "")
	blocked := true
	e.svc.d.PhoneBlocks = func(ports.BotID) bool { return blocked }
	var lc *ports.LcError
	if err := e.start(bot); !errors.As(err, &lc) || lc.Body["reason"] != "phone_mode" || len(e.startedArgs()) != 0 {
		t.Fatalf("%v", err)
	}
	if _, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{PhoneReturn: true}); err != nil {
		t.Fatal(err)
	}
}

func TestAnIdleRestartLeavesPhoneModeAlone(t *testing.T) {
	e := newLaunchEnv(t, "")
	bot := e.kindBot("phone", "claude", "")
	e.mustStart(bot)
	e.svc.d.OnPhone = func(ports.BotID) bool { return true }
	var lc *ports.LcError
	if _, err := e.svc.RestartBotWith(context.Background(), bot.ID, ports.StartOpts{RequireIdle: true}); !errors.As(err, &lc) || lc.Body["busy"] != "phone_mode" {
		t.Fatalf("%v", err)
	}
	if len(e.startedArgs()) != 1 {
		t.Fatal("restarted")
	}
}
