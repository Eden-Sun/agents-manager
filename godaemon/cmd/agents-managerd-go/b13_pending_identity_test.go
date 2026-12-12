//go:build unix

package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const b13Session = "b13session"

const b13Identities = `
[[identities]]
name = "cx-run"
kind = "codex"
host = "gpu"
[identities.env]
CODEX_HOME = "/srv/codex-run"

[[identities]]
name = "cx-bot"
kind = "codex"
host = "gpu"
[identities.env]
CODEX_HOME = "/srv/codex-bot"
`

type b13Conns struct{}

func (b13Conns) StatusOf(name string) (mgr.Status, bool) {
	return mgr.Status{Connected: name == "gpu"}, true
}

func b13Setup(t *testing.T, runIdentity *string) (*remoteBox, db.Bot, db.Run) {
	t.Helper()
	b := newRemoteBox(t, b13Identities)
	b.hosts.authority.Conns = b13Conns{}
	kind := "id"
	herdr := portstest.NewFakeHerdrPort(portstest.NewCallLog())
	herdr.SetAgent(ports.HerdrAgentInfo{Name: "b13-pane", PaneID: "b13-pane", AgentSession: &ports.HerdrAgentSession{Kind: &kind, Value: b13Session}})
	b.rt.HerdrPort = herdr
	apibotExec(t, b.core, "INSERT INTO projects(id,path,label,host,created_at) VALUES('b13-p','/tmp/b13-p','b13-p','gpu','t')")
	apibotExec(t, b.core, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by,identity) VALUES('b13-bot','b13-p','b13-bot','codex','t','t','user','cx-bot')")
	var bot *db.Bot
	if err := b.store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](context.Background(), q, "b13-bot")
		return err
	}); err != nil || bot == nil {
		t.Fatalf("bot: %v %+v", err, bot)
	}
	launched := *bot
	if runIdentity != nil {
		launched.Identity = runIdentity
	}
	rev := launchrev.Of(launched)
	apibotExec(t, b.core, "INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,herdr_session,started_at,runtime_identity,launch_rev) VALUES('b13-run','b13-bot','running','idle','b13-pane','b13-bot','am-gpu','t',?,?)", ptrOrNil(runIdentity), rev)
	var run *db.Run
	if err := b.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](context.Background(), q, "b13-run")
		return err
	}); err != nil || run == nil {
		t.Fatalf("run: %v %+v", err, run)
	}
	return b, *bot, *run
}

func ptrOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func b13Str(s string) *string { return &s }

func TestPendingQuestionForwardsTheRunsStartedIdentityNotTheBotsCurrentOne(t *testing.T) {
	b, bot, run := b13Setup(t, b13Str("cx-run"))
	b.pending.rollouts.RemotePending(context.Background(), bot, run, "gpu", b13Session)
	if b.sent("/srv/codex-run") != 1 || b.sent("/srv/codex-bot") != 0 {
		t.Fatalf("forwarded to run=%d bot=%d, want the started identity's CODEX_HOME only", b.sent("/srv/codex-run"), b.sent("/srv/codex-bot"))
	}
}

func TestPendingQuestionFallsBackToTheBotsIdentityWhenTheRunHasNoneRecorded(t *testing.T) {
	b, bot, run := b13Setup(t, nil)
	b.pending.rollouts.RemotePending(context.Background(), bot, run, "gpu", b13Session)
	if b.sent("/srv/codex-bot") != 1 || b.sent("/srv/codex-run") != 0 {
		t.Fatalf("forwarded to bot=%d run=%d, want the bot's CODEX_HOME only", b.sent("/srv/codex-bot"), b.sent("/srv/codex-run"))
	}
}

func TestPendingQuestionForwardsOnlyTheLiveHerdrSession(t *testing.T) {
	b, bot, run := b13Setup(t, b13Str("cx-run"))
	b.pending.rollouts.RemotePending(context.Background(), bot, run, "gpu", "b13other")
	if b.sent("b13other") != 0 {
		t.Fatalf("a session that is not the live one was forwarded %d times", b.sent("b13other"))
	}
	b.pending.rollouts.RemotePending(context.Background(), bot, run, "gpu", b13Session)
	if b.sent(b13Session) != 1 {
		t.Fatalf("the live session was forwarded %d times, want 1", b.sent(b13Session))
	}
}
