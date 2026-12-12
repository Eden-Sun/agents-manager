package main

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/loginprompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestALoginFlipToLoggedInClearsThePromptOnlyOnTheFlipThroughTheWiring(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := t.Context()
	const host = hosts.LocalHost
	fence, err := c.hosts.auth.Fence(ctx, host)
	if err != nil || fence == nil {
		t.Fatalf("local fence=%+v, err=%v", fence, err)
	}
	no, yes := false, true
	acct := "a@b.test"
	seed := tools.UnknownIdentity("cc1", "claude", tools.SourceShell, nil)
	seed.LoggedIn = &no
	if !c.hosts.tools.Publish(ctx, c.hosts.auth, host, tools.HostTools{Tools: map[string]tools.ToolInfo{}, Identities: map[string]tools.IdentityInfo{"cc1": seed}}, *fence) {
		t.Fatal("could not publish the logged-out identity")
	}
	if !c.lcTurn.loginNeed.Mark(host, "cc1", loginprompt.ViaTurn) {
		t.Fatal("precondition: the marker was not set")
	}
	q := &quotaRun{c: c}

	q.recordIdentity(ctx, host, "cc1", *fence, &no, nil, nil)
	if _, ok := c.lcTurn.loginNeed.Get(host, "cc1"); !ok {
		t.Fatal("still logged out is not a flip: the prompt must stay")
	}

	q.recordIdentity(ctx, host, "cc1", *fence, &yes, &acct, nil)
	if _, ok := c.lcTurn.loginNeed.Get(host, "cc1"); ok {
		t.Fatal("logging in flips the identity to logged in: the prompt must clear")
	}

	c.lcTurn.loginNeed.Mark(host, "cc1", loginprompt.ViaTurn)
	q.recordIdentity(ctx, host, "cc1", *fence, &yes, nil, nil)
	if _, ok := c.lcTurn.loginNeed.Get(host, "cc1"); !ok {
		t.Fatal("already logged in and no new information is not a flip: the prompt must not be cleared")
	}
}
