package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	voiceCallLoopName     = "voice-call"
	voiceCallShutdownWait = 8 * time.Second
	voiceCallLeftoverTry  = 2 * time.Second
	voiceCallLeftoverMax  = 5
	voiceCallScreenLines  = 60
)

type voiceCallBots struct{ c *core }

var _ voicecall.Bots = voiceCallBots{}

func (c *core) wireVoiceCalls(dataDir string) (*voicecall.Service, *voicecall.Phone) {
	audio := voicecall.NewALSA(dataDir)
	host := &phoneHost{c: c, audio: audio, audioReady: audio.Ready, env: voicecall.PhoneEnv(dataDir, voiceLoginDir())}
	phone := voicecall.NewPhone(dataDir, host)
	c.phone, c.phoneHost = phone, host
	svc := &voicecall.Service{Bots: voiceCallBots{c}, Asks: delivery.ClaudeOpenChoiceMenu, Phone: phone, Audio: audio, NewID: db.NewULID, Timing: voicecall.DefaultTiming()}
	if c.opts.live {
		c.recover = append(c.recover, step{order: phoneLoadOrder, name: phoneLoadStep, run: func(context.Context) error {
			phone.Load()
			return nil
		}})
	}
	c.loops = append(c.loops, loop{name: voiceCallLoopName, run: func(ctx context.Context) {
		if c.opts.live {
			c.recoverVoiceCall(ctx, svc, audio)
			go func() {
				defer gosafe.Recover("phone readiness")
				host.watchReady(ctx)
			}()
			phone.Run(ctx)
		}
		<-ctx.Done()
		svc.Shutdown(voiceCallShutdownWait)
	}})
	return svc, phone
}

func (c *core) recoverVoiceCall(ctx context.Context, svc *voicecall.Service, audio *voicecall.ALSA) {
	if err := audio.Prepare(); err != nil {
		slog.Warn("voice call: the audio files could not be written", "error", err)
	}
	left, err := audio.Leftover()
	if err != nil {
		slog.Warn("voice call: the record of the previous call could not be read", "error", err)
	}
	if left != nil {
		slog.Info("voice call: hanging up a call left by the previous daemon", "bot", left.BotID)
		for range voiceCallLeftoverMax {
			if ctx.Err() != nil {
				return
			}
			if svc.HangUpLeftover(ctx, *left) {
				if err := audio.Settled(); err != nil {
					slog.Warn("voice call: the record of the previous call could not be removed", "error", err)
				}
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(voiceCallLeftoverTry):
			}
		}
	}
}

func (b voiceCallBots) load(ctx context.Context, id string) (bot *db.Bot, run *db.Run, host string, err error) {
	err = b.c.store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, id); err != nil || bot == nil || bot.DeletedAt != nil {
			bot = nil
			return err
		}
		if run, err = db.ActiveRun(ctx, q, id); err != nil {
			return err
		}
		host, err = db.BotHost(ctx, q, id)
		return err
	})
	return bot, run, host, err
}

func (b voiceCallBots) Bot(ctx context.Context, id string) (voicecall.Bot, error) {
	bot, run, host, err := b.load(ctx, id)
	if err != nil || bot == nil {
		return voicecall.Bot{}, err
	}
	out := voicecall.Bot{Tools: b.c.voiceCallTools(*bot, host)}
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
	bot, run, _, err := b.load(ctx, id)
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
	return pane.herdr.PaneSendKeys(ctx, pane.fence, pane.session, *run.PaneID, keys)
}
