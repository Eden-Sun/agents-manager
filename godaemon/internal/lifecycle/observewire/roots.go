package observewire

import (
	"context"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

type Identities interface {
	ForHost(ctx context.Context, host, name string) *ports.IdentityInfo
	LocalHome() string
}

type RemoteHomes interface {
	CachedHome(ctx context.Context, host string) (string, bool)
}

type RootDeps struct {
	Store      *db.CoreStore
	Files      ports.LocalFS
	Identities Identities
	Remote     RemoteHomes
}

func botEnv(bot db.Bot) map[string]string {
	var out map[string]string
	if err := serdejson.UnmarshalString(bot.EnvJSON, &out); err != nil {
		return nil
	}
	return out
}

func identityName(bot db.Bot) (string, bool) {
	if bot.Identity == nil || *bot.Identity == "" {
		return "", false
	}
	return *bot.Identity, true
}

func (d RootDeps) botHost(ctx context.Context, bot string) (string, error) {
	var host string
	err := d.Store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	return host, err
}

func (d RootDeps) identityEnv(ctx context.Context, host string, bot db.Bot, key string) (string, bool) {
	name, ok := identityName(bot)
	if !ok {
		return "", false
	}
	id := d.Identities.ForHost(ctx, host, name)
	if id == nil {
		return "", false
	}
	v, ok := id.Env[key]
	return v, ok
}

func (d RootDeps) CodexHome(ctx context.Context, bot db.Bot) (string, bool) {
	home := d.Identities.LocalHome()
	if home == "" {
		return "", false
	}
	value, set := d.identityEnv(ctx, hostexec.LocalHost, bot, "CODEX_HOME")
	if v, ok := botEnv(bot)["CODEX_HOME"]; ok {
		value, set = v, true
	}
	if value = strings.TrimSpace(value); set && value != "" {
		return config.ExpandHome(value, home), true
	}
	return home + "/.codex", true
}

func (d RootDeps) LocalCodexHome(ctx context.Context, bot db.Bot) (string, bool) {
	host, err := d.botHost(ctx, bot.ID)
	if err != nil || host != hostexec.LocalHost {
		return "", false
	}
	return d.CodexHome(ctx, bot)
}

func (d RootDeps) AgyHome(ctx context.Context, bot db.Bot) (string, bool) {
	host, err := d.botHost(ctx, bot.ID)
	if err != nil {
		return "", false
	}
	var hostHome *string
	if host == hostexec.LocalHost {
		if h := d.Identities.LocalHome(); h != "" {
			hostHome = &h
		}
	} else if h, ok := d.Remote.CachedHome(ctx, host); ok {
		hostHome = &h
	}
	var identityHome, botHome *string
	if v, ok := d.identityEnv(ctx, host, bot, "HOME"); ok {
		identityHome = &v
	}
	if v, ok := botEnv(bot)["HOME"]; ok {
		botHome = &v
	}
	return transcriptread.AgyHomeFrom(hostHome, identityHome, botHome)
}

func (d RootDeps) ClaudeConfigDir(ctx context.Context, bot db.Bot) (string, bool) {
	home := d.Identities.LocalHome()
	if home != "" && bot.Model != nil && muse.IsMetaClaudeBot(bot.Kind, *bot.Model) {
		return muse.ClaudeAPIConfigDir(home), true
	}
	if v := strings.TrimSpace(botEnv(bot)["CLAUDE_CONFIG_DIR"]); v != "" && home != "" {
		return config.ExpandHome(v, home), true
	}
	if home == "" {
		return "", false
	}
	if v, ok := d.identityEnv(ctx, hostexec.LocalHost, bot, "CLAUDE_CONFIG_DIR"); ok {
		return config.ExpandHome(v, home), true
	}
	return home + "/.claude", true
}

type botRoots struct {
	d   RootDeps
	bot db.Bot
}

func (d RootDeps) For(bot db.Bot) transcriptread.Roots { return botRoots{d: d, bot: bot} }

func (r botRoots) Kind() string { return r.bot.Kind }

func (r botRoots) IsLocal(ctx context.Context) (bool, bool) {
	host, err := r.d.botHost(ctx, r.bot.ID)
	if err != nil {
		return false, false
	}
	return host == hostexec.LocalHost, true
}

func (r botRoots) ClaudeConfigDir(ctx context.Context) (string, bool) {
	return r.d.ClaudeConfigDir(ctx, r.bot)
}

func (r botRoots) CodexHome(ctx context.Context) (string, bool) { return r.d.CodexHome(ctx, r.bot) }

func (r botRoots) AgyHome(ctx context.Context) (string, bool) { return r.d.AgyHome(ctx, r.bot) }

func (d RootDeps) TranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	ok := transcriptread.AllowedFor(ctx, d.Files, d.For(bot), path)
	if !ok {
		local, known := d.For(bot).IsLocal(ctx)
		cfg, cfgOK := d.ClaudeConfigDir(ctx, bot)
		slog.Warn("DIAG transcript refused", "local", local, "known", known, "cfg", cfg, "cfgOK", cfgOK, "roots", transcriptread.TrustedRootsFor(ctx, d.For(bot)), "botenv", botEnv(bot)["CLAUDE_CONFIG_DIR"], "home", d.Identities.LocalHome())
	}
	return ok
}

func (d RootDeps) LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	return transcriptread.LocalAllowedFor(ctx, d.Files, d.For(bot), path)
}
