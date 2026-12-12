package clihooks

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
)

type RemoteAgy struct {
	Remote
	Instance string
}

func (a RemoteAgy) Install(ctx context.Context, identityHome *string) (bool, error) {
	realHome, err := a.Home(ctx)
	if err != nil {
		return false, err
	}
	home := realHome
	if identityHome != nil {
		if h := strings.TrimSpace(*identityHome); h != "" {
			home = h
		}
	}
	hooks := home + "/.gemini/config/hooks.json"
	settings := home + "/.gemini/antigravity-cli/settings.json"
	if _, err := a.ReadText(ctx, hooks); err != nil {
		return false, err
	}
	if _, err := a.ReadText(ctx, settings); err != nil {
		return false, err
	}
	root := hosts.RemoteRootFor(a.Instance, a.Instance != "")
	dispatcher := realHome + "/" + root + "/" + agy.DispatchSH
	out, err := a.run(ctx, agy.WriteRemoteDispatcherScript(dispatcher, agy.RemoteDispatchScript(root, a.Instance)))
	if err != nil {
		return false, err
	}
	if !strings.Contains(out, "AM_AGY_DISPATCH_OK") {
		return false, errors.New("remote agy dispatcher install did not confirm:\n" + strings.TrimSpace(out))
	}
	name := agy.HookName(a.Instance)
	guard := hosts.SHQuote(realHome+"/"+root+"/"+killguard.RemoteSH) + " agy"
	changed, err := a.UpdateFile(ctx, hooks, func(existing string) (string, bool, error) {
		return agy.HooksMergeRemote(existing, name, dispatcher, guard)
	})
	if err != nil {
		return false, err
	}
	statusline := hosts.SHQuote(dispatcher) + " state"
	c, err := a.UpdateFile(ctx, settings, func(existing string) (string, bool, error) {
		return agy.StatuslineMerge(existing, statusline)
	})
	if err != nil {
		return false, err
	}
	changed = changed || c
	slog.Info("remote agy hooks installed", "host", a.Fence.HostID, "dispatcher", dispatcher, "changed", changed)
	return changed, nil
}
