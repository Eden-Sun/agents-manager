package admin

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type CageStore interface {
	CagedWorkspace(ctx context.Context, botID string) (*string, error)
	ShareWorkspace(ctx context.Context, botID string) (*string, error)
}

type LocalShare interface {
	EnsureInbox(folder string) error
	Instructions(folder string) string
	MarkShareKeep(botID string)
	UnmarkShareKeep(botID string)
	InstallPrompt(botID string, data []byte) (string, error)
}

type PrepareDeps struct {
	Store CageStore
	Local LocalShare
	Sites SiteEnv
}

type BotRef struct {
	ID      string
	Kind    string
	Persona *string
}

var errPrepareNotWired = errors.New("share cage dependencies are not wired")

func upstream(msg string) *ports.LcError { return &ports.LcError{Kind: ports.LcUpstream, Message: msg} }

func Prepare(ctx context.Context, d PrepareDeps, bot BotRef, host string) (*string, error) {
	if d.Store == nil || d.Local == nil || d.Sites == nil {
		return nil, upstream("cannot tell whether bot " + bot.ID + " is a restricted share bot: " + errPrepareNotWired.Error())
	}
	ws, err := d.Store.CagedWorkspace(ctx, bot.ID)
	if err != nil {
		return nil, upstream("cannot tell whether bot " + bot.ID + " is a restricted share bot: " + err.Error())
	}
	if ws == nil {
		dir, err := d.Store.ShareWorkspace(ctx, bot.ID)
		if err == nil && dir != nil {
			if host == hosts.LocalHost {
				_ = d.Local.EnsureInbox(*dir)
				d.Local.MarkShareKeep(bot.ID)
			} else if site, err := RemoteSiteFor(ctx, d.Sites, bot.ID); err == nil {
				if err := site.EnsureInbox(ctx); err != nil {
					slog.Warn("remote trusted share folder inbox not ensured", "bot", bot.ID, "host", host, "error", err)
				}
				if err := site.MarkShareKeep(ctx, true); err != nil {
					slog.Warn("remote trusted share outbox keep mark not written", "bot", bot.ID, "host", host, "error", err)
				}
			}
		}
		return nil, nil
	}
	if err := CheckProfile(bot.Kind, host, true); err != nil {
		return nil, err
	}
	if host == hosts.LocalHost {
		if err := d.Local.EnsureInbox(*ws); err != nil {
			return nil, upstream("restricted bot folder " + *ws + ": " + err.Error())
		}
		d.Local.MarkShareKeep(bot.ID)
		return ws, nil
	}
	site, err := RemoteSiteFor(ctx, d.Sites, bot.ID)
	if err != nil {
		return nil, err
	}
	if err := CagePreflightRestricted(ctx, site.Conn); err != nil {
		return nil, err
	}
	if err := site.EnsureInbox(ctx); err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			return nil, upstream("restricted bot folder " + *ws + " on " + host + " is gone")
		case errors.Is(err, ErrUnavailable):
			return nil, unreachable()
		}
		return nil, upstream("restricted bot folder " + *ws + " on " + host + ": " + err.Error())
	}
	if err := site.MarkShareKeep(ctx, true); err != nil {
		slog.Warn("remote restricted share outbox keep mark not written", "bot", bot.ID, "host", host, "error", err)
	}
	return ws, nil
}

func InstallPrompt(ctx context.Context, d PrepareDeps, bot BotRef, host, workspace string, env map[string]any) (string, error) {
	if d.Local == nil || d.Sites == nil {
		return "", errPrepareNotWired
	}
	var outbox *string
	if o, ok := envString(env, "AM_OUTBOX"); ok {
		outbox = &o
	}
	if host != hosts.LocalHost {
		site, err := RemoteSiteFor(ctx, d.Sites, bot.ID)
		if err != nil {
			return "", errors.New("遠端分享 bot 的位置：" + lcMessage(err))
		}
		md, err := site.Instructions(ctx)
		if err != nil {
			return "", errors.New("讀不到遠端資料夾的指示：" + err.Error())
		}
		text := SystemPrompt(workspace, outbox, bot.Persona, md)
		dir := site.Root + "/bots/" + bot.ID
		if err := WritePrivateFiles(ctx, site.Conn, dir, []PrivateFile{{Name: PromptFile, Data: []byte(strings.TrimRight(text, "\n"))}}); err != nil {
			return "", errors.New("寫不進遠端的系統提示：" + err.Error())
		}
		return dir + "/" + PromptFile, nil
	}
	md := d.Local.Instructions(workspace)
	return d.Local.InstallPrompt(bot.ID, []byte(SystemPrompt(workspace, outbox, bot.Persona, md)))
}

type CoreLocalShare struct {
	MarkKeep   func(botID string)
	UnmarkKeep func(botID string)
	Prompt     func(botID string, data []byte) (string, error)
}

func (c CoreLocalShare) EnsureInbox(folder string) error {
	f, err := core.EnsureInbox(folder)
	if err != nil {
		return err
	}
	return f.Close()
}

func (c CoreLocalShare) Instructions(folder string) string { return core.Instructions(folder) }

func (c CoreLocalShare) MarkShareKeep(botID string) {
	if c.MarkKeep == nil {
		slog.Warn("could not mark the share bot's outbox as kept", "bot", botID, "error", "local keep mark not wired")
		return
	}
	c.MarkKeep(botID)
}

func (c CoreLocalShare) UnmarkShareKeep(botID string) {
	if c.UnmarkKeep == nil {
		slog.Warn("could not unmark a deleted share bot's outbox", "bot", botID, "error", "local keep mark not wired")
		return
	}
	c.UnmarkKeep(botID)
}

func (c CoreLocalShare) InstallPrompt(botID string, data []byte) (string, error) {
	if c.Prompt == nil {
		return "", errPrepareNotWired
	}
	p, err := c.Prompt(botID, data)
	if err != nil {
		return "", err
	}
	if filepath.Base(p) != PromptFile {
		return "", errors.New("prompt installer returned an unexpected path")
	}
	return p, nil
}
