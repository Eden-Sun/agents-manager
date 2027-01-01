package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	voiceCallLoopName     = "voice-call"
	voiceCallShutdownWait = 8 * time.Second
	voiceCallScreenLines  = 60
)

type voiceCallBots struct{ c *core }

var _ voicecall.Bots = voiceCallBots{}

func (c *core) wireVoiceCalls(dataDir string) *voicecall.Pool {
	audio := voicecall.NewALSA(dataDir)
	macs := &macHosts{c: c, tunnels: c.outbound.ssh}
	mac := &voicecall.Mac{Dir: voicecall.Dir(dataDir), Host: macs, Helper: voicecall.MacHelper(), Timing: voicecall.DefaultMacTiming()}
	host := &callHost{c: c, conf: voicecall.ConfPath(dataDir), ready: audio.Ready, macs: macs}
	c.callHost = host
	svc := &voicecall.Pool{
		Bots: voiceCallBots{c}, Audio: callAudioByHost{host: host, local: audio, mac: mac},
		NewID: db.NewULID, Timing: voicecall.DefaultTiming(), HostOf: host.hostOf, Local: tools.LocalHost,
	}
	var recoverCall func(context.Context)
	if c.opts.live {
		recoverCall = svc.PrepareRecovery(audio)
	}
	mac.HangUp = svc.HangUpLeftover
	talk := c.callTalk()
	svc.Talk = talk
	svc.Greeting = func() [][]byte { return c.meetings.greeting() }
	svc.Language = func() [][]byte { return c.meetings.language() }
	c.calls = svc
	c.meetings = c.newMeetings(dataDir, macs, mac)
	c.loops = append(c.loops, loop{name: voiceCallLoopName, run: func(ctx context.Context) {
		func() {
			defer gosafe.Recover("voice call startup recovery")
			if recoverCall != nil {
				defer recoverCall(ctx)
			}
			if !c.opts.live || ctx.Err() != nil {
				return
			}
			c.meetings.open(ctx)
			if err := talk.Recover(ctx); err != nil {
				slog.Warn("voice call: blocks of earlier calls could not be closed", "error", err)
			}
		}()
		if c.opts.live && ctx.Err() == nil {
			spawnLegacyRestore(ctx, voicecall.NewLegacy(dataDir, host))
			c.watchCallMacs(ctx, macs, mac)
		}
		<-ctx.Done()
		c.meetings.shutdown(voiceCallShutdownWait)
		svc.Shutdown(voiceCallShutdownWait)
	}})
	return svc
}

func (b voiceCallBots) Bot(ctx context.Context, id string) (voicecall.Bot, error) {
	bot, project, run, shared, err := b.c.callHost.load(ctx, id)
	if err != nil || bot == nil {
		return voicecall.Bot{}, err
	}
	out := voicecall.Bot{Supported: b.c.callHost.supported(*bot, project.Host, shared), Tools: b.c.voiceCallTools(*bot, project.Host)}
	if run != nil {
		out.RunID, out.Running, out.Blocked = run.ID, run.State == "running" && run.PaneID != nil, run.AgentStatus == "blocked"
	}
	return out, nil
}

func (b voiceCallBots) Lock(ctx context.Context, id string) (func(), error) {
	g, err := b.c.rt.BotLock.LockBot(ctx, id)
	if err != nil {
		return nil, err
	}
	return g.Unlock, nil
}

func (b voiceCallBots) pane(ctx context.Context, id, runID string) (apiPane, *db.Bot, *db.Run, error) {
	bot, _, run, _, err := b.c.callHost.load(ctx, id)
	if err != nil {
		return apiPane{}, nil, nil, err
	}
	if bot == nil || run == nil || run.ID != runID || run.State != "running" || run.PaneID == nil {
		return apiPane{}, nil, nil, voicecall.ErrOtherRun
	}
	pane, ok := b.c.apiPaneForRun(ctx, *run)
	if !ok {
		return apiPane{}, nil, nil, ports.NewPortError(ports.PortUnavailable, "no Herdr session is available for this run")
	}
	return pane, bot, run, nil
}

func (b voiceCallBots) Composer(ctx context.Context, id, runID string) (string, error) {
	pane, bot, run, err := b.pane(ctx, id, runID)
	if err != nil {
		return "", err
	}
	snap, err := b.c.lcSend.send.Draft.Snapshot(ctx, apiDraftPane{pane}, *run, *bot)
	if err != nil {
		return "", err
	}
	state, _ := snap["state"].(string)
	return state, nil
}

func (b voiceCallBots) Screen(ctx context.Context, id, runID string) (string, error) {
	pane, _, run, err := b.pane(ctx, id, runID)
	if err != nil {
		return "", err
	}
	read, err := pane.herdr.PaneRead(ctx, pane.fence, pane.session, *run.PaneID, ports.PaneReadVisible, voiceCallScreenLines)
	if err != nil {
		return "", err
	}
	if read.PaneID != "" && read.PaneID != *run.PaneID {
		return "", voicecall.ErrOtherRun
	}
	return read.Text, nil
}

func (b voiceCallBots) SendText(ctx context.Context, id, runID, text string) error {
	pane, _, run, err := b.pane(ctx, id, runID)
	if err != nil {
		return err
	}
	return pane.herdr.PaneSendText(ctx, pane.fence, pane.session, *run.PaneID, text)
}

func (b voiceCallBots) SendKeys(ctx context.Context, id, runID string, keys ...string) error {
	pane, _, run, err := b.pane(ctx, id, runID)
	if err != nil {
		return err
	}
	if voicecall.HungUp(ctx) {
		return voicecall.ErrHungUp
	}
	return pane.herdr.PaneSendKeys(ctx, pane.fence, pane.session, *run.PaneID, keys)
}
