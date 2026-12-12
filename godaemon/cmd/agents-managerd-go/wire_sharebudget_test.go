package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type budgetSiteEnv struct{}

func (budgetSiteEnv) RemoteWired() error { return nil }

func (budgetSiteEnv) ShareSiteRow(context.Context, string, bool) (*admin.SiteRow, error) {
	return nil, nil
}
func (budgetSiteEnv) HostConn(context.Context, string) (*admin.FencedConn, bool) { return nil, false }
func (budgetSiteEnv) LocalOutbox(string) (string, bool)                          { return "", false }
func (budgetSiteEnv) Instance() (string, bool)                                   { return "", false }
func (budgetSiteEnv) RemoteWired() error                                         { return nil }

func TestOnlyALiveDaemonMeasuresRemoteShareBudgets(t *testing.T) {
	t.Cleanup(func() { sharecore.SetRemoteBudget(nil) })
	env := budgetSiteEnv{}
	wireShareBudget(ports.ModeLive, env)
	if got, ok := sharecore.CurrentRemoteBudget().(admin.RemoteBudget); !ok || got.Env != env {
		t.Fatalf("live wires the site env: %#v", sharecore.CurrentRemoteBudget())
	}
	wireShareBudget(ports.ModeReplay, env)
	if sharecore.CurrentRemoteBudget() != nil {
		t.Fatal("shadow mode never measures remote hosts")
	}
	wireShareBudget(ports.ModeLive, env)
	wireShareBudget(ports.ModeLive, nil)
	if sharecore.CurrentRemoteBudget() != nil {
		t.Fatal("live without a site env fails closed")
	}
}

func TestBuildingTheShadowCoreLeavesRemoteShareBudgetsUnmeasured(t *testing.T) {
	t.Cleanup(func() { sharecore.SetRemoteBudget(nil) })
	sharecore.SetRemoteBudget(admin.RemoteBudget{Env: budgetSiteEnv{}})
	_, _ = buildCore(options{mode: ports.ModeReplay})
	if sharecore.CurrentRemoteBudget() != nil {
		t.Fatal("buildCore clears the remote budget in shadow mode")
	}
}
