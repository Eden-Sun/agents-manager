package main

import (
	"context"
	"errors"
	"strings"

	apirewind "github.com/Eden-Sun/agents-manager/godaemon/internal/api/rewind"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rewind"
)

func wireRewind(c *core) {
	apirewind.Configure(apirewind.Runtime{
		Store: c.store, Locks: c.rt.BotLock, PaneFor: c.rewindPaneFor, Timing: rewind.DefaultTiming,
		Ready: func() bool {
			return c.rt.Mode == ports.ModeLive && c.rt.HostRuntime != nil && c.rt.HerdrPort != nil && c.rt.BotLock != nil && c.store != nil
		},
	})
	c.onShutdown = append(c.onShutdown, apirewind.Reset)
}

type rewindPane struct {
	apiDraftPane
	c   *core
	ctx context.Context
	run db.Run
}

var errRewindTarget = errors.New("rewind: run or pane is no longer available")

func (c *core) rewindPaneFor(ctx context.Context, run db.Run) (rewind.Pane, error) {
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return nil, errRewindTarget
	}
	target, ok := c.apiPaneForRun(ctx, run)
	if !ok || strings.TrimSpace(target.session) == "" {
		return nil, errRewindTarget
	}
	p := rewindPane{apiDraftPane: apiDraftPane{target}, c: c, ctx: ctx, run: run}
	if err := p.check(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p rewindPane) check() error {
	ctx, run := p.ctx, p.run
	hosts := p.c.rt.HostRuntime
	current, err := hosts.CurrentFence(ctx, p.fence.HostID)
	if err != nil || current == nil || !current.SameAuthority(p.fence) {
		return errRewindTarget
	}
	session, err := hosts.SessionForRun(ctx, run.ID)
	if err != nil || session == nil || *session != p.session {
		return errRewindTarget
	}
	connected, err := hosts.IsConnected(ctx, p.fence, p.session)
	if err != nil || !connected {
		return errRewindTarget
	}
	return p.c.store.Read(func(q db.CoreConn) error {
		runs, err := db.ActiveRunsForPane(ctx, q, p.fence.HostID, *run.PaneID, p.session, p.session)
		if err != nil {
			return err
		}
		if len(runs) != 1 || runs[0].ID != run.ID || runs[0].BotID != run.BotID || runs[0].State != "running" || !sameRewindID(runs[0].NativeSessionID, run.NativeSessionID) || !sameRewindID(runs[0].HerdrSession, run.HerdrSession) {
			return errRewindTarget
		}
		to, err := db.BotHandedOffTo(ctx, q, run.BotID)
		if err != nil || to != nil {
			return errRewindTarget
		}
		return nil
	})
}

func sameRewindID(a, b *string) bool { return a == b || a != nil && b != nil && *a == *b }

func (p rewindPane) Read() (string, error) {
	if err := p.check(); err != nil {
		return "", err
	}
	r, err := p.ReadSnapshot(p.ctx, *p.run.PaneID, "visible", 80)
	if err != nil {
		return "", err
	}
	if r.PaneID != "" && r.PaneID != *p.run.PaneID {
		return "", errRewindTarget
	}
	return r.Text, nil
}

func (p rewindPane) SendText(text string) error {
	if err := p.check(); err != nil {
		return err
	}
	return p.herdr.PaneSendText(p.ctx, p.fence, p.session, *p.run.PaneID, text)
}

func (p rewindPane) SendKeys(keys []string) error {
	if err := p.check(); err != nil {
		return err
	}
	return p.apiDraftPane.SendKeys(p.ctx, *p.run.PaneID, keys)
}
