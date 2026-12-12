package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestLauncherSkipsRejectedRemoteFallback(t *testing.T) {
	c := hostsCore(t)
	ctx := t.Context()
	auth, f, exec, _ := probeFixture(t, "")
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		cfg.Identities = []tools.Identity{
			{Name: "cc1", Kind: "claude", Env: map[string]string{"FIXTURE_TOKEN": "FAKE_VALUE"}},
			{Name: "cc2", Kind: "claude"},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	exec.SetExecResult(tools.ProbeSh, ports.ExecResult{Stdout: "AM_ALIAS_BLOCKED cc1\nAM_ALIAS_END\n"})
	d := tools.Deps{
		Exec: exec, Auth: auth, Cache: c.hosts.tools, Now: func() string { return "NOW" },
		Config: func(context.Context) []tools.Identity { return c.configIdentities() },
	}
	if _, err := tools.Detect(ctx, d, "box", f); err != nil {
		t.Fatal(err)
	}

	ids, err := c.launcherSources(c.lcRun.run.Base).Identities(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tools.IdentityForHost(ids, "cc1"); ok {
		t.Error("launcher accepted rejected identity")
	}
	if _, ok := tools.IdentityForHost(ids, "cc2"); !ok {
		t.Error("launcher skipped available identity")
	}
}
