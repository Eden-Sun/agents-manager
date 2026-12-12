package main

import (
	"context"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type shareCreation struct{ c *core }

var _ interface {
	ReserveShareBot(ctx context.Context, host, botID, profile string, folder apicore.ShareFolder, replay bool) (apicore.ShareWorkspace, error)
	FinishShareBot(ctx context.Context, host, botID string, ws apicore.ShareWorkspace, created bool)
	KeepNewRemoteShare(ctx context.Context, botID string)
} = shareCreation{}

func (s shareCreation) live(what string) bool {
	if s.c.rt.Mode == ports.ModeLive {
		return true
	}
	s.c.log.Warn("share bot creation refused", "error", s.c.outbound.guard(what))
	return false
}

func (s shareCreation) ReserveShareBot(ctx context.Context, host, botID, profile string, folder apicore.ShareFolder, replay bool) (apicore.ShareWorkspace, error) {
	if !s.live("建立分享 bot 的資料夾") {
		return apicore.ShareWorkspace{}, admin.NotWired("share bot folder")
	}
	in := sharecore.ShareFolderIn{Kind: folder.Kind, Name: folder.Name, Path: folder.Path}
	ws, made, err := admin.ReserveShareBotOn(context.WithoutCancel(ctx), s.c.share.admin, host, botID, profile, in, replay)
	if err != nil {
		return apicore.ShareWorkspace{}, err
	}
	return apicore.ShareWorkspace{Workspace: ws, CreatedFolder: made}, nil
}

func (s shareCreation) FinishShareBot(ctx context.Context, host, botID string, ws apicore.ShareWorkspace, created bool) {
	if s.live("分享 bot 建立的收尾") {
		admin.FinishShareBotOn(context.WithoutCancel(ctx), s.c.share.admin, host, botID, ws.Workspace, ws.CreatedFolder, created)
	}
}

func (s shareCreation) KeepNewRemoteShare(ctx context.Context, botID string) {
	if s.live("分享 bot 的遠端保留標記") {
		admin.KeepNewRemoteShare(context.WithoutCancel(ctx), s.c.share.keep, botID)
	}
}
