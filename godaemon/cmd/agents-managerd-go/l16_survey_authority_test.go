package main

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/surveydismiss"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type l16SurveyPane struct {
	*portstest.FakeHerdrPort
	readTarget func(ports.HostFence, ports.SessionID, string, ports.PaneReadSource, uint32)
	read       func(int) string
	reads      int
	keys       []string
}

func (p *l16SurveyPane) PaneRead(_ context.Context, fence ports.HostFence, session ports.SessionID, pane string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	p.readTarget(fence, session, pane, source, lines)
	p.reads++
	return ports.HerdrPaneRead{PaneID: pane, Source: string(source), Text: p.read(p.reads)}, nil
}

func (p *l16SurveyPane) PaneSendKeys(_ context.Context, fence ports.HostFence, session ports.SessionID, pane string, keys []string) error {
	p.readTarget(fence, session, pane, "visible", 80)
	p.keys = append(p.keys, keys...)
	return nil
}

func TestSurveySendsNoKeyWhenItsAuthorityChangesDuringTheFinalRead(t *testing.T) {
	frame, err := os.ReadFile("../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-feedback-survey.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change string
		reason string
	}{
		{name: "dialog", reason: surveydismiss.ReasonScreenChanged},
		{name: "pane", change: "UPDATE runs SET pane_id='%2' WHERE id='r'", reason: surveydismiss.ReasonAuthorityChange},
		{name: "session", change: "UPDATE runs SET herdr_session='another' WHERE id='r'", reason: surveydismiss.ReasonAuthorityChange},
		{name: "run", change: `UPDATE runs SET state='exited' WHERE id='r';
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, herdr_session, pane_typed, started_at)
VALUES ('replacement','b','running','idle','%1','l3','test',1,'2026-12-12T00:00:00.000Z')`, reason: surveydismiss.ReasonAuthorityChange},
		{name: "host_generation", reason: surveydismiss.ReasonAuthorityChange},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			c := shadowCore(t, nil)
			l3Exec(t, c, l3Seed+"UPDATE projects SET host='remote' WHERE id='p'")
			c.hosts.auth.Apply([]hosts.HostCfg{{Name: "remote", SSH: "unused", HerdrSession: "test"}})
			fence, err := c.hosts.auth.CurrentFence(ctx, "remote")
			if err != nil || fence == nil {
				t.Fatalf("host fence = %v, %v", fence, err)
			}
			var run *db.Run
			if err := c.store.Read(func(q db.CoreConn) error {
				var err error
				run, err = db.ActiveRun(ctx, q, "b")
				return err
			}); err != nil || run == nil {
				t.Fatalf("active run = %v, %v", run, err)
			}
			pane := &l16SurveyPane{
				FakeHerdrPort: portstest.NewFakeHerdrPort(portstest.NewCallLog()),
				readTarget: func(got ports.HostFence, session ports.SessionID, pane string, source ports.PaneReadSource, lines uint32) {
					if got.HostID != fence.HostID || got.Generation != fence.Generation || session != "test" || pane != "%1" || source != "visible" || lines != 80 {
						t.Errorf("target = %s/%d/%s/%s/%s/%d", got.HostID, got.Generation, session, pane, source, lines)
					}
				},
				read: func(n int) string {
					if n != 2 {
						return string(frame)
					}
					if tc.change != "" {
						l3Exec(t, c, tc.change)
					}
					switch tc.name {
					case "dialog":
						return "Do you want to proceed?\n❯ 1. Yes\n  2. No\n"
					case "host_generation":
						next, ok := c.hosts.auth.Reconnect("remote")
						if !ok || next.Generation == fence.Generation {
							t.Fatalf("host generation did not change: %v, %v", next, ok)
						}
					}
					return string(frame)
				},
			}
			c.rt.HerdrPort = pane
			clock := portstest.NewFakeClock(0)
			var reasons []string
			d, err := surveydismiss.New(surveydismiss.Deps{
				Store: c.store, Routes: surveyRoutes{c},
				FirstGiveUp: func(_ string, reason string) bool {
					reasons = append(reasons, reason)
					return false
				},
				Sleep: func(_ context.Context, d time.Duration) { clock.Advance(d) },
			})
			if err != nil {
				t.Fatal(err)
			}
			if dismissed := d.DismissIfSurvey(ctx, *run); dismissed || pane.reads != 2 || len(pane.keys) != 0 || !slices.Equal(reasons, []string{tc.reason}) {
				t.Fatalf("dismissed=%v reads=%d keys=%q give-up=%q", dismissed, pane.reads, pane.keys, reasons)
			}
		})
	}
}
