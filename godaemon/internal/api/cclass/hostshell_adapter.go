package cclass

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/loginassist"
)

type ShellService struct {
	*hostshell.Service
}

func shellOut(s hostshell.Shell) HostShell {
	return HostShell{Host: s.Host, HerdrSession: s.HerdrSession, WorkspaceID: s.WorkspaceID, TabID: s.TabID, PaneID: s.PaneID, CWD: s.CWD, CreatedAt: s.CreatedAt}
}

func (a ShellService) Open(ctx context.Context, host string, cwd *string) (HostShell, error) {
	s, err := a.Service.Open(ctx, host, cwd)
	return shellOut(s), err
}

func (a ShellService) List(ctx context.Context, host string) ([]HostShell, error) {
	list, err := a.Service.List(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]HostShell, len(list))
	for i, s := range list {
		out[i] = shellOut(s)
	}
	return out, nil
}

var _ HostShells = ShellService{}

var _ LoginAssist = (*loginassist.Assist)(nil)
