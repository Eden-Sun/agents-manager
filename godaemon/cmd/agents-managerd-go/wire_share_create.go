package main

import (
	"context"
	"os"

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

func (s shareCreation) refuse(what string) error {
	if s.c.rt.Mode == ports.ModeLive {
		return nil
	}
	return s.c.deny.refuse(what)
}

func (s shareCreation) ReserveShareBot(ctx context.Context, host, botID, profile string, folder apicore.ShareFolder, replay bool) (apicore.ShareWorkspace, error) {
	if err := s.refuse("建立分享 bot 的資料夾"); err != nil {
		lc := admin.NotWired("share folders")
		lc.Message, lc.Cause = err.Error(), err
		return apicore.ShareWorkspace{}, lc
	}
	ws, made, err := admin.ReserveShareBotOn(ctx, s.c.share.admin, host, botID, profile, sharecore.ShareFolderIn{Kind: folder.Kind, Name: folder.Name, Path: folder.Path}, replay)
	if err != nil {
		return apicore.ShareWorkspace{}, err
	}
	return apicore.ShareWorkspace{Workspace: ws, CreatedFolder: made}, nil
}

func (s shareCreation) FinishShareBot(ctx context.Context, host, botID string, ws apicore.ShareWorkspace, created bool) {
	if err := s.refuse("收尾分享 bot 的資料夾"); err != nil {
		s.c.log.Warn("share bot reservation not finished", "bot", botID, "error", err)
		return
	}
	admin.FinishShareBotOn(context.WithoutCancel(ctx), s.c.share.admin, host, botID, ws.Workspace, ws.CreatedFolder, created)
}

func (s shareCreation) KeepNewRemoteShare(ctx context.Context, botID string) {
	if err := s.refuse("標記遠端分享 outbox"); err != nil {
		s.c.log.Warn("remote share outbox keep mark not written", "bot", botID, "error", err)
		return
	}
	admin.KeepNewRemoteShare(context.WithoutCancel(ctx), s.c.share.keep, botID)
}

func (c *core) shareRemover() func(string) error {
	if c.rt.Mode == ports.ModeLive {
		return os.RemoveAll
	}
	return c.shareRemoveAll
}
