package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/apicap"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/nativeprompt"
	apibotrt "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/delivertext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

type apibotCap struct {
	apicap.Checker
	c *core
}

type apibotStart struct {
	apicap.Starts
	c *core
}

type apibotPrompt struct {
	nativeprompt.PromptAPI
	c *core
}

func wireAPIBotPorts(c *core) error {
	prompter, err := apibotrt.NewPrompter(c.apibot.native, apibotrt.PromptDeps{
		Maintenance: apibotWindow{c},
		Attachments: apibotAttachments{c},
		Compose:     delivertext.Compose,
		Spawner:     c.apibot.prod,
		Publish: func(ctx context.Context, bot, messageID string) {
			c.lcSend.send.Prompts.PublishPromptMessage(ctx, bot, messageID)
		},
	})
	if err != nil {
		return err
	}
	c.apibot.apiCap = &apibotCap{Checker: apicap.Checker{Store: c.store, Limits: apibotCapLimits{c}}, c: c}
	c.apibot.apiStart = &apibotStart{Starts: apicap.Starts{API: startAPIBots{c.apibot.native}}, c: c}
	c.apibot.apiPrompt = &apibotPrompt{PromptAPI: nativeprompt.PromptAPI{Prompter: prompter}, c: c}
	return nil
}

func (c *core) apibotPortGaps() []string {
	w := &c.apibot
	if w.peers == nil || w.native == nil || w.prod == nil {
		return []string{"apibot"}
	}
	gaps := w.peers.missing()
	for _, g := range []struct {
		name    string
		missing bool
	}{
		{"lcRun.stop", w.peers.Stop != nil && w.peers.Stop() == nil},
		{"lcRun.run", c.lcRun.run == nil},
		{"lcPoll.messages", w.peers.Messages != nil && c.lcPoll.messages == nil},
		{"rt.Maintenance", c.rt.Maintenance == nil},
		{"rt.EventSink", c.rt.EventSink == nil},
		{"rt.TurnEvents", c.rt.TurnEvents == nil},
		{"lcRun.peers.StartSends", c.apibotSends() == nil},
		{"lcSend.Prompts", c.lcSend.send == nil || c.lcSend.send.Prompts == nil},
	} {
		if g.missing {
			gaps = append(gaps, g.name)
		}
	}
	return gaps
}

func (c *core) apibotRouteGap() string {
	if gaps := c.apibotPortGaps(); len(gaps) > 0 {
		return "apibot：" + strings.Join(gaps, "、")
	}
	return ""
}

func (c *core) apibotPortGate() error {
	if gap := c.apibotRouteGap(); gap != "" {
		return apiPortMissing(gap)
	}
	return nil
}

func (a *apibotCap) RouteGap(string) string { return a.c.apibotRouteGap() }

func (a *apibotStart) RouteGap(string) string { return a.c.apibotRouteGap() }

func (a *apibotPrompt) RouteGap(string) string { return a.c.apibotRouteGap() }

func (a *apibotCap) TotalCapReached(ctx context.Context, kind string) (bool, string, string, error) {
	if err := a.c.apibotPortGate(); err != nil {
		return false, "", "", err
	}
	return a.Checker.TotalCapReached(ctx, kind)
}

func (a *apibotStart) NativeStart(ctx context.Context, bot string) (*string, error) {
	if err := a.c.apibotPortGate(); err != nil {
		return nil, err
	}
	return a.Starts.NativeStart(ctx, bot)
}

func (a *apibotPrompt) APINativePromptTTL(ctx context.Context, bot ports.BotID, text, clientRequestID string, ttlSecs int64, attachmentIDs []string, replyJSON *string) (ports.PromptOut, error) {
	if err := a.c.apibotPortGate(); err != nil {
		return ports.PromptOut{}, err
	}
	return a.PromptAPI.APINativePromptTTL(ctx, bot, text, clientRequestID, ttlSecs, attachmentIDs, replyJSON)
}

var errAPIBotCapUnreadable = errors.New("api total cap config is unreadable")

type apibotCapLimits struct{ c *core }

var _ apicap.LimitsSource = apibotCapLimits{}

func (s apibotCapLimits) CapLimits(ctx context.Context) (apicap.Limits, error) {
	refuse := func(why string) (apicap.Limits, error) {
		if !relay.IsCapWaitContext(ctx) {
			slog.Warn("API bot dispatch refused: the total cap settings cannot be read", "reason", why)
		}
		return apicap.Limits{}, errAPIBotCapUnreadable
	}
	raw, err := s.c.rt.LocalFS.ReadFile(ctx, config.PathIn(s.c.rt.RuntimeMeta.DataDir()), 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return refuse("missing")
	case err != nil:
		return refuse("read")
	case len(bytes.TrimSpace(raw)) == 0:
		return refuse("blank")
	}
	cfg, err := config.Parse(raw)
	if err != nil {
		return refuse("parse")
	}
	claude, openai := cfg.ClaudeAPI.APIBot, cfg.OpenAIAPI.APIBot
	return apicap.Limits{
		ClaudeUSD: claude.TotalCapUSD, ClaudeSince: claude.TotalCapSince,
		OpenAIUSD: openai.TotalCapUSD, OpenAISince: openai.TotalCapSince,
	}, nil
}

type apibotWindow struct{ c *core }

var _ ports.MaintenancePort = apibotWindow{}

func (apibotWindow) PortMode() ports.Mode { return ports.ModeReplay }

func (w apibotWindow) WindowHeld(ctx context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	if w.c.rt.Maintenance == nil {
		return nil, nil, apiPortMissing("rt.Maintenance")
	}
	return w.c.rt.Maintenance.WindowHeld(ctx)
}

func (c *core) apibotSends() start.Sends {
	if c.lcRun.peers == nil || c.lcRun.peers.StartSends == nil {
		return nil
	}
	return c.lcRun.peers.StartSends()
}

type apibotAttachments struct{ c *core }

var _ apibotrt.PromptAttachments = apibotAttachments{}

func (a apibotAttachments) Resolve(ctx context.Context, bot string, ids []string) ([]apibotrt.PromptAttachment, error) {
	sends := a.c.apibotSends()
	if sends == nil {
		return nil, apiPortMissing("lcRun.peers.StartSends")
	}
	files, err := sends.ResolveAttachments(ctx, bot, ids)
	if err != nil {
		return nil, err
	}
	out := make([]apibotrt.PromptAttachment, len(files))
	for i, f := range files {
		out[i] = apibotrt.PromptAttachment{ID: f.ID, Name: f.Name, MIME: f.Mime, Size: f.Size, Path: f.Path}
	}
	return out, nil
}

func (a apibotAttachments) BindTx(ctx context.Context, q db.CoreConn, messageID string, items []apibotrt.PromptAttachment) error {
	sends := a.c.apibotSends()
	if sends == nil {
		return apiPortMissing("lcRun.peers.StartSends")
	}
	files := make([]start.Attachment, len(items))
	for i, f := range items {
		files[i] = start.Attachment{ID: f.ID, Name: f.Name, Mime: f.MIME, Size: f.Size, Path: f.Path}
	}
	return sends.BindAttachmentsTx(ctx, q, messageID, files)
}

type apiRelayAPIBots struct{ c *core }

var _ relay.APIBots = apiRelayAPIBots{}

func (a apiRelayAPIBots) TotalCapReached(ctx context.Context, kind string) (bool, string, string, error) {
	return a.c.apibot.apiCap.TotalCapReached(ctx, kind)
}

func (a apiRelayAPIBots) NativeStart(ctx context.Context, bot string) (*string, error) {
	return a.c.apibot.apiStart.NativeStart(ctx, bot)
}

func (a apiRelayAPIBots) NativePrompt(ctx context.Context, bot, text, crid string) (string, error) {
	out, err := a.c.apibot.apiPrompt.APINativePromptTTL(ctx, bot, text, crid, nativePromptTTLSecs, nil, nil)
	return out.TurnID, err
}
