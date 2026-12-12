package main

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
)

type l46Menu struct{ ports.RunPaneReader }

func (l46Menu) ReadRunPane(context.Context, ports.BotID, *ports.SessionID, string, ports.PaneReadSource, uint32) (*string, error) {
	s := "Select login method:\n> 1. Google OAuth\n  2. API key\n"
	return &s, nil
}

func TestL46AgyLoginMenuBlocksTheRunWithoutPressingKeys(t *testing.T) {
	c := shadowCore(t, nil)
	seedTurnBot(t, c, "UPDATE bots SET kind='agy'; UPDATE runs SET pane_id='pane'")
	h := portstest.NewFakeHerdrPort(portstest.NewCallLog())
	c.rt.HerdrPort = h
	c.rt.RunPaneReader = l46Menu{}
	pane := "pane"
	c.events.in.SessionPause.(*events.SessionPause).Observe(t.Context(), db.Run{ID: "r", BotID: "b", State: "running", AgentStatus: "idle", PaneID: &pane})
	l12Want(t, "login menu", l12Rows(t, c, "SELECT agent_status FROM runs WHERE id='r'"), "blocked")
	label := c.lcObs.paused.AgyLabel("r")
	if label == nil || !strings.Contains(*label, "Google OAuth") || len(h.CallsSnapshot()) != 0 {
		t.Fatalf("label=%v herdr=%v", label, h.CallsSnapshot())
	}
}
