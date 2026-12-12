package runwire

import (
	"context"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

type launcherShare struct {
	admin.CoreLocalShare
	confine string
}

func (s launcherShare) EnsureInbox(folder string) error {
	if s.confine != "" {
		rel, err := filepath.Rel(s.confine, folder)
		if err != nil || !filepath.IsLocal(rel) {
			return ports.NewPortError(ports.PortUnavailable, "shadow 模式不在 shadow 目錄外建分享收件匣")
		}
	}
	return s.CoreLocalShare.EnsureInbox(folder)
}

func (x launcherExtras) prepareDeps(ctx context.Context) admin.PrepareDeps {
	var d admin.PrepareDeps
	if x.src.Share != nil {
		d = x.src.Share()
	}
	local := admin.CoreLocalShare{Prompt: func(botID string, data []byte) (string, error) {
		return x.installLocalPrompt(ctx, botID, data)
	}}
	if d.Local != nil {
		local.MarkKeep, local.UnmarkKeep = d.Local.MarkShareKeep, d.Local.UnmarkShareKeep
	}
	share := launcherShare{CoreLocalShare: local}
	if x.r.Base.RT.Mode != ports.ModeLive {
		share.confine = x.r.Base.DataDir
	}
	d.Local = share
	return d
}

func (x launcherExtras) installLocalPrompt(ctx context.Context, botID string, data []byte) (string, error) {
	dir, err := x.r.Setup.Meta.BotDir(botID)
	if err != nil {
		return "", err
	}
	files := x.r.Setup.FS
	if err := files.MkdirAll(ctx, dir, 0o700); err != nil {
		return "", err
	}
	st, err := files.Stat(ctx, dir)
	if err != nil {
		return "", err
	}
	if st.Mode().Perm()&0o077 != 0 {
		if err := files.Chmod(ctx, dir, 0o700); err != nil {
			return "", err
		}
	}
	path := filepath.Join(dir, admin.PromptFile)
	return path, files.WriteFileAtomic(ctx, path, data, 0o600)
}

func botRef(bot db.Bot) admin.BotRef {
	return admin.BotRef{ID: bot.ID, Kind: bot.Kind, Persona: bot.Persona}
}

func (x launcherExtras) PrepareRestrictedBot(ctx context.Context, bot db.Bot, host string) (*string, error) {
	return admin.Prepare(ctx, x.prepareDeps(ctx), botRef(bot), host)
}

func (x launcherExtras) CageEnvironment(ctx context.Context, env map[string]any, bot db.Bot, host string) error {
	_, id, err := x.identities(ctx, bot, host)
	if err != nil {
		return err
	}
	var identityEnv map[string]string
	if id != nil {
		identityEnv = id.Env
	}
	if host == LocalHost {
		h, err := x.hostAt(ctx, host, nil)
		if err != nil {
			return err
		}
		home, err := x.r.Setup.Hosts.Home(ctx, h.Fence)
		if err != nil {
			return err
		}
		admin.CageEnv(env, identityEnv, home)
		return nil
	}
	site, err := admin.RemoteSiteFor(ctx, x.prepareDeps(ctx).Sites, bot.ID)
	if err != nil {
		return err
	}
	admin.CageEnv(env, identityEnv, site.Home)
	env["PATH"] = admin.RemoteCagePath(site.Conn.RemotePath(), site.Home)
	return nil
}

func (x launcherExtras) InstallRestrictedPrompt(ctx context.Context, bot db.Bot, host, workspace string, env map[string]any) (string, error) {
	return admin.InstallPrompt(ctx, x.prepareDeps(ctx), botRef(bot), host, workspace, env)
}

func (launcherExtras) RestrictedLaunchArgs(env map[string]any, promptPath string) []string {
	return admin.LaunchArgs(env, promptPath)
}
