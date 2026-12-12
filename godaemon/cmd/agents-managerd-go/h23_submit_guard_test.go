package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
)

type h23SubmitRoutes struct {
	shadowHerdrRoutes
	client *herdr.Client
}

func (r h23SubmitRoutes) SessionClient(ports.HostID, ports.SessionID) (*herdr.Client, bool) {
	return r.client, true
}

func TestH23SubmitCodeToAnUnregisteredLoginPaneDoesNotReadOrSend(t *testing.T) {
	c := hostsCore(t)
	runRecovery(t, c)
	c.hosts.link.Remote = fixedConns{"gpu": {Connected: true}}
	c.outbound.herdrRoutes = h23SubmitRoutes{shadowHerdrRoutes{c}, herdr.NewClient(filepath.Join(t.TempDir(), "unused"))}
	log := portstest.NewCallLog()
	c.rt.HerdrPort = portstest.NewFakeHerdrPort(log)
	if err := wireHostShells(c); err != nil {
		t.Fatal(err)
	}
	c.hostSvc.shells.Register(hostshell.Shell{Host: "gpu", PaneID: "synthetic-pane", HerdrSession: "am-gpu", CreatedAt: "synthetic"})
	before := c.deny.Calls()
	_, err := c.hostSvc.assist.SubmitCode(context.Background(), "gpu", "synthetic-pane", "FAKE1234")
	if calls := log.Snapshot(); len(calls) != 0 {
		t.Fatalf("unregistered login reached fake Herdr: %v", calls)
	}
	if c.deny.Calls() != before {
		t.Fatal("unregistered login attempted an external operation")
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcNotFound || lc.Message != "login pane" {
		t.Fatalf("unexpected result: %v", err)
	}
}
