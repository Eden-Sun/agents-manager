package admin

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type AdminStore interface {
	LiveBotProject(ctx context.Context, botID string) (projectID string, found bool, err error)
	ProjectLive(ctx context.Context, projectID string) (bool, error)
	IsShareBot(ctx context.Context, botID string) (bool, error)
	Share(ctx context.Context, botID string) (*core.ShareRow, error)
	InsertShareBot(ctx context.Context, botID, profile, workspace string) error
	DeleteRestricted(ctx context.Context, botID string) error
	SetBotCwd(ctx context.Context, botID, workspace string) error
}

type ShareConfig interface {
	ShareBaseURL(ctx context.Context) (*string, error)
	FoldersRoot(ctx context.Context) (*string, error)
}

type HostConns interface {
	HostConn(ctx context.Context, host string) (*FencedConn, bool)
	RemoteWired() error
}

type AdminDeps struct {
	Store        AdminStore
	Cfg          ShareConfig
	Local        LocalShare
	Hosts        HostConns
	Home         string
	DataDir      string
	RemoveAll    func(path string) error
	Created      func(path string)
	Kept         func(path string)
	Canonicalize func(path string) (string, error)
}

var ErrNotWired = core.ErrNotWired

var errAdminNotWired = errors.New("share admin dependencies are not wired")

func dbErr(err error) error { return upstream("share store: " + err.Error()) }

func StoreErr(err error) error { return dbErr(err) }

func NotWired(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUnavailable, Message: "not_wired: " + what, Body: map[string]any{
		"error": "unavailable", "reason": "not_wired", "what": what, "retryable": false,
	}}
}

func cfgErr(err error) error {
	if errors.Is(err, ErrNotWired) {
		return NotWired("share settings")
	}
	return upstream(err.Error())
}

func ShareBase(raw *string) (string, bool) {
	if raw == nil {
		return "", false
	}
	b := strings.TrimRight(trimUnicode(*raw), "/")
	rest, ok := strings.CutPrefix(b, "https://")
	if !ok {
		rest, ok = strings.CutPrefix(b, "http://")
	}
	if !ok || rest == "" || strings.ContainsFunc(rest, isRustWhitespace) || strings.ContainsAny(rest, "?#") {
		return "", false
	}
	return b, true
}

func ShareableBot(ctx context.Context, d AdminDeps, id string) (bool, error) {
	if d.Store == nil {
		return false, upstream(errAdminNotWired.Error())
	}
	projectID, found, err := d.Store.LiveBotProject(ctx, id)
	if err != nil {
		return false, upstream(err.Error())
	}
	if !found {
		return false, &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}
	}
	live, err := d.Store.ProjectLive(ctx, projectID)
	if err != nil {
		return false, upstream(err.Error())
	}
	if !live {
		return false, &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}
	}
	ok, err := d.Store.IsShareBot(ctx, id)
	if err != nil {
		return false, dbErr(err)
	}
	return ok, nil
}

func NotShareable(id string) error {
	return ports.NewLcConflict("not_shareable", map[string]any{"bot_id": id, "message": "只有建立時選「分享用（受限）」或「信任分享」的 bot 能分享；既有 bot 不能切換，要分享請新建一顆"})
}

func shareBaseOf(ctx context.Context, d AdminDeps) (string, bool, error) {
	if d.Cfg == nil {
		return "", false, NotWired("share settings")
	}
	raw, err := d.Cfg.ShareBaseURL(ctx)
	if err != nil {
		return "", false, cfgErr(err)
	}
	b, ok := ShareBase(raw)
	return b, ok, nil
}

func BaseURL(ctx context.Context, d AdminDeps) (string, error) {
	b, ok, err := shareBaseOf(ctx, d)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ports.NewLcConflict("share_not_configured", map[string]any{"message": "config.toml 的 [share] base_url（Tailscale Funnel 的 https 網址）還沒設定"})
	}
	return b, nil
}

func State(ctx context.Context, d AdminDeps, id string) (map[string]any, error) {
	if d.Store == nil {
		return nil, upstream(errAdminNotWired.Error())
	}
	row, err := d.Store.Share(ctx, id)
	if err != nil {
		return nil, dbErr(err)
	}
	base, hasBase, err := shareBaseOf(ctx, d)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"shareable":    true,
		"enabled":      row != nil,
		"url":          nil,
		"needs_rotate": row != nil && row.Token == nil,
		"token_hint":   nil,
		"created_at":   nil,
		"last_used_at": nil,
		"allow_embed":  row != nil && row.AllowEmbed,
	}
	if row != nil {
		out["token_hint"] = row.TokenHint
		out["created_at"] = row.CreatedAt
		if row.LastUsedAt != nil {
			out["last_used_at"] = *row.LastUsedAt
		}
		if row.Token != nil && hasBase {
			out["url"] = base + "/s/" + *row.Token
		}
	}
	return out, nil
}

func isConflict(err error) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == ports.LcConflict
}

func (d AdminDeps) removeCreated(dir string) {
	if d.RemoveAll == nil {
		slog.Warn("created share folder left in place: folder removal is not wired", "dir", dir)
		return
	}
	if err := d.RemoveAll(dir); err != nil {
		slog.Warn("created share folder left in place", "dir", dir, "error", err)
	}
}

func ReserveShareBot(ctx context.Context, d AdminDeps, botID, profile string, folder core.ShareFolderIn, replay bool) (string, bool, error) {
	if d.Store == nil || d.Cfg == nil || d.Local == nil {
		return "", false, upstream(errAdminNotWired.Error())
	}
	var dir string
	created := false
	switch folder.Kind {
	case "existing":
		p, err := core.CheckExistingFolder(folder.Path, d.Home, d.DataDir)
		if err != nil {
			return "", false, err
		}
		dir = p
	case "new":
		rootCfg, err := d.Cfg.FoldersRoot(ctx)
		if err != nil {
			return "", false, cfgErr(err)
		}
		root := core.FolderRoot(rootCfg, d.Home)
		p, err := core.CreateNewFolder(root, folder.Name, d.Home, d.DataDir)
		switch {
		case err == nil:
			dir, created = p, true
			if d.Created != nil {
				d.Created(dir)
			}
		case isConflict(err) && replay:
			joined := strings.TrimRight(root, "/") + "/" + folder.Name
			dir = joined
			if d.Canonicalize != nil {
				if c, err := d.Canonicalize(joined); err == nil {
					dir = c
				}
			}
		default:
			return "", false, err
		}
	default:
		return "", false, core.FolderBad("不認得的資料夾種類")
	}
	if err := d.Local.EnsureInbox(dir); err != nil {
		if created {
			d.removeCreated(dir)
		}
		return "", false, upstream("share folder inbox: " + err.Error())
	}
	if err := d.Store.InsertShareBot(ctx, botID, profile, dir); err != nil {
		if created {
			d.removeCreated(dir)
		}
		return "", false, dbErr(err)
	}
	return dir, created, nil
}

func ReserveShareBotOn(ctx context.Context, d AdminDeps, host, botID, profile string, folder core.ShareFolderIn, replay bool) (string, bool, error) {
	if host == hosts.LocalHost {
		return ReserveShareBot(ctx, d, botID, profile, folder, replay)
	}
	return ReserveRemoteShareBot(ctx, d, host, botID, profile, folder, replay)
}

func ReserveRemoteShareBot(ctx context.Context, d AdminDeps, host, botID, profile string, folder core.ShareFolderIn, replay bool) (string, bool, error) {
	if d.Store == nil || d.Cfg == nil || d.Hosts == nil {
		return "", false, upstream(errAdminNotWired.Error())
	}
	if err := d.Hosts.RemoteWired(); err != nil {
		return "", false, NotWired(strings.TrimPrefix(err.Error(), "not_wired: "))
	}
	rootCfg, rootErr := d.Cfg.FoldersRoot(ctx)
	if errors.Is(rootErr, ErrNotWired) {
		return "", false, cfgErr(rootErr)
	}
	conn, ok := d.Hosts.HostConn(ctx, host)
	if !ok || conn == nil {
		return "", false, unreachable()
	}
	if profile == core.ProfileRestricted {
		if err := CagePreflightRestricted(ctx, conn); err != nil {
			return "", false, err
		}
	} else if err := PreflightConnected(conn); err != nil {
		return "", false, PreflightConflict(err)
	}
	home, err := conn.Home(ctx)
	if err != nil {
		return "", false, unreachable()
	}
	inst, hasInst := conn.Instance()
	if rootErr != nil {
		return "", false, cfgErr(rootErr)
	}
	var ws string
	created := false
	switch folder.Kind {
	case "existing":
		p, err := remoteExisting(ctx, conn, folder.Path)
		if err != nil {
			return "", false, err
		}
		ws = p
	case "new":
		if err := core.CheckNewFolderName(folder.Name); err != nil {
			return "", false, err
		}
		root := core.RemoteFolderRoot(rootCfg, home)
		p, err := CreateFolder(ctx, conn, root, folder.Name)
		switch {
		case err == nil:
			if err := remoteCheckPath(ctx, conn, p, home); err != nil {
				rmdirMade(ctx, conn, host, home, inst, hasInst, botID, p)
				return "", false, err
			}
			ws, created = p, true
		case errors.Is(err, ErrExists) && replay:
			p, err := remoteExisting(ctx, conn, root+"/"+folder.Name)
			if err != nil {
				return "", false, err
			}
			ws = p
		case errors.Is(err, ErrExists):
			return "", false, ports.NewLcConflict("folder_exists", map[string]any{"path": root + "/" + folder.Name, "host": host, "message": "遠端這個名字的資料夾已經有了；要用它請選「既有資料夾」，不然換個名字"})
		default:
			return "", false, remoteFolderError(err)
		}
	default:
		return "", false, core.FolderBad("不認得的資料夾種類")
	}
	site, ok := RemoteSiteAt(conn, host, home, inst, hasInst, botID, ws)
	if !ok {
		return "", false, unreachable()
	}
	if err := site.EnsureInbox(ctx); err != nil {
		if created {
			_ = site.RemoveCreatedFolder(ctx)
		}
		if errors.Is(err, ErrUnavailable) {
			return "", false, unreachable()
		}
		return "", false, upstream("share folder inbox on " + host + ": " + err.Error())
	}
	if err := d.Store.InsertShareBot(ctx, botID, profile, ws); err != nil {
		if created {
			_ = site.RemoveCreatedFolder(ctx)
		}
		return "", false, dbErr(err)
	}
	return ws, created, nil
}

func remoteExisting(ctx context.Context, conn *FencedConn, p string) (string, error) {
	t := trimUnicode(p)
	if !strings.HasPrefix(t, "/") {
		return "", core.FolderBad("既有資料夾要給絕對路徑")
	}
	r, err := ResolveFolder(ctx, conn, t)
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			return "", core.FolderBad("找不到這個資料夾")
		case errors.Is(err, ErrUntrusted):
			return "", core.FolderBad("這個路徑含符號連結、或不是資料夾（遠端只收實體路徑）")
		case errors.Is(err, ErrUnavailable):
			return "", unreachable()
		}
		return "", upstream("resolve remote folder: " + err.Error())
	}
	if !r.OwnedByMe {
		return "", core.FolderBad("這個資料夾不是 SSH 登入的使用者擁有的")
	}
	if why, bad := core.UnsafeRemoteFolderReason(r.Physical, r.HomePhysical, r.RootPhysical); bad {
		return "", core.FolderBad(why)
	}
	return r.Physical, nil
}

func remoteCheckPath(ctx context.Context, conn *FencedConn, p, home string) error {
	r, err := ResolveFolder(ctx, conn, home)
	if err != nil {
		return remoteFolderError(err)
	}
	if why, bad := core.UnsafeRemoteFolderReason(p, r.HomePhysical, r.RootPhysical); bad {
		return core.FolderBad(why)
	}
	return nil
}

func rmdirMade(ctx context.Context, conn *FencedConn, host, home, inst string, hasInst bool, botID, p string) {
	if site, ok := RemoteSiteAt(conn, host, home, inst, hasInst, botID, p); ok {
		_ = site.RemoveCreatedFolder(ctx)
	}
}

func remoteFolderError(err error) error {
	var unsafe *UnsafeError
	switch {
	case errors.Is(err, ErrUnavailable):
		return unreachable()
	case errors.As(err, &unsafe):
		return core.FolderBad(unsafe.Why)
	case errors.Is(err, ErrUntrusted):
		return core.FolderBad("遠端的資料夾路徑含符號連結，或不是資料夾")
	case errors.Is(err, ErrNotFound):
		return core.FolderBad("找不到這個資料夾")
	}
	return upstream("remote folder: " + err.Error())
}

func FinishRestricted(ctx context.Context, d AdminDeps, botID, workspace string, createdFolder, created bool) {
	if d.Store == nil {
		slog.Warn("could not finish the restricted bot reservation", "bot", botID, "error", errAdminNotWired)
		return
	}
	if created {
		if err := d.Store.SetBotCwd(ctx, botID, workspace); err != nil {
			slog.Warn("could not point the restricted bot's cwd at its folder", "bot", botID, "error", err)
		}
		if d.Local != nil {
			d.Local.MarkShareKeep(botID)
		}
		if createdFolder && d.Kept != nil {
			d.Kept(workspace)
		}
		return
	}
	if err := d.Store.DeleteRestricted(ctx, botID); err != nil {
		slog.Warn("could not roll back a restricted bot reservation", "bot", botID, "error", err)
	}
	if createdFolder {
		d.removeCreated(workspace)
	}
}

func FinishShareBotOn(ctx context.Context, d AdminDeps, host, botID, workspace string, createdFolder, created bool) {
	if host == hosts.LocalHost {
		FinishRestricted(ctx, d, botID, workspace, createdFolder, created)
		return
	}
	if d.Store == nil {
		slog.Warn("could not finish the remote share bot reservation", "bot", botID, "error", errAdminNotWired)
		return
	}
	if created {
		if err := d.Store.SetBotCwd(ctx, botID, workspace); err != nil {
			slog.Warn("could not point the restricted bot's cwd at its folder", "bot", botID, "error", err)
		}
		return
	}
	if err := d.Store.DeleteRestricted(ctx, botID); err != nil {
		slog.Warn("could not roll back a restricted bot reservation", "bot", botID, "error", err)
	}
	if !createdFolder {
		return
	}
	var conn *FencedConn
	ok := false
	if d.Hosts != nil {
		conn, ok = d.Hosts.HostConn(ctx, host)
	}
	if !ok || conn == nil {
		slog.Warn("could not get host connection to clean up folder "+workspace, "bot", botID, "host", host)
		return
	}
	home, err := conn.Home(ctx)
	if err != nil {
		slog.Warn("could not resolve remote home to clean up folder "+workspace, "bot", botID, "host", host, "error", err)
		return
	}
	inst, hasInst := conn.Instance()
	rmdirMade(ctx, conn, host, home, inst, hasInst, botID, workspace)
}
