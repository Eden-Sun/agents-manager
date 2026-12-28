package main

import (
	"slices"
	"testing"

	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type backfillHome struct{ pendingIdentities }

func (backfillHome) LocalHome() string { return "/fake/home" }

func TestTheBackfillSeesTheHomeAndModelOfEveryLocalCodexAccount(t *testing.T) {
	c := shadowCore(t, nil)
	c.lcObs.peers.identities = backfillHome{pendingIdentities{c}}
	q := &quotaRun{c: c}
	if uses, ready, err := q.codexHomeUses(t.Context()); ready || err != nil || uses != nil {
		t.Fatal("ready before the identities of this host are known", uses, err)
	}
	fence, err := c.hosts.auth.Fence(t.Context(), "local")
	if err != nil || fence == nil {
		t.Fatal(fence, err)
	}
	ids := []tools.Identity{{Name: "co1", Kind: "codex", Env: map[string]string{"CODEX_HOME": "/fake/co1"}}, {Name: "co2", Kind: "codex", Env: map[string]string{"CODEX_HOME": "/fake/co2"}}, {Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/fake/cc1"}}}
	if !c.hosts.tools.Publish(t.Context(), c.hosts.auth, "local", tools.HostTools{Tools: map[string]tools.ToolInfo{}, ShellIdentities: ids}, *fence) {
		t.Fatal("tools were not published")
	}
	wireExec(t, c, `INSERT INTO projects (id,path,label,host,created_at) VALUES ('bf-p','/tmp/bf','p','local','t'),('bf-r','/tmp/bf','r','gpu','t')`)
	wireExec(t, c, `INSERT INTO bots (id,project_id,name,kind,identity,model,env_json,hook_token,created_at) VALUES
		('bf-1','bf-p','one','codex','co1','configured','{}','t','t'),
		('bf-2','bf-p','two','codex',NULL,'own-home','{"CODEX_HOME":"/fake/own"}','t','t'),
		('bf-3','bf-r','three','codex','co1','remote','{}','t','t'),
		('bf-4','bf-p','four','claude',NULL,'claude-model','{}','t','t')`)
	wireExec(t, c, `INSERT INTO runs (id,bot_id,state,agent_status,runtime_model,runtime_identity,started_at) VALUES ('bf-run','bf-1','running','idle','running-model','co2','t')`)
	uses, ready, err := q.codexHomeUses(t.Context())
	if !ready || err != nil {
		t.Fatal(ready, err)
	}
	for _, want := range []rq.CodexHomeUse{
		{Home: "/fake/co1", Key: "codex:co1"}, {Home: "/fake/co2", Key: "codex:co2"},
		{Home: "/fake/co2", Key: "codex:co2", Model: "running-model"}, {Home: "/fake/own", Key: "codex", Model: "own-home"},
	} {
		if !slices.Contains(uses, want) {
			t.Errorf("%+v is missing in %+v", want, uses)
		}
	}
	if len(uses) != 5 || uses[0] != (rq.CodexHomeUse{Home: "/fake/home/.codex", Key: "codex"}) {
		t.Fatalf("%+v", uses)
	}
}
