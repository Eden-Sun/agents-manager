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
	root := hosts.RemoteRootFor(a.Instance, a.Instance != "")
	dispatcher := realHome + "/" + root + "/" + agy.DispatchSH
	name := agy.HookName(a.Instance)
	guard := hosts.SHQuote(realHome+"/"+root+"/"+killguard.RemoteSH) + " agy"
	mergeHooks := func(existing string) (string, bool, error) {
		return agy.HooksMergeRemote(existing, name, dispatcher, guard)
	}
	mergeSettings := agy.StatuslineUnmerge
	if err := a.preflightFile(ctx, hooks, mergeHooks); err != nil {
		return false, err
	}
	if err := a.preflightFile(ctx, settings, mergeSettings); err != nil {
		return false, err
	}
	out, err := a.run(ctx, agy.WriteRemoteDispatcherScript(dispatcher, agy.RemoteDispatchScript(root, a.Instance)))
	if err != nil {
		return false, err
	}
	if !strings.Contains(out, "AM_AGY_DISPATCH_OK") {
		return false, errors.New("remote agy dispatcher install did not confirm:\n" + strings.TrimSpace(out))
	}
	guardPath := realHome + "/" + root + "/" + killguard.RemoteSH
	out, err = a.run(ctx, "for F in "+hosts.SHQuote(dispatcher)+" "+hosts.SHQuote(guardPath)+"; do [ -f \"$F\" ] && [ -x \"$F\" ] || { printf 'AM_AGY_HOOK_MISSING %s\\n' \"$F\"; exit 0; }; done\nprintf 'AM_AGY_HOOK_READY\\n'\n")
	if err != nil {
		return false, err
	}
	if !strings.Contains(out, "AM_AGY_HOOK_READY") {
		return false, errors.New("remote agy hook is missing or not executable on " + a.Fence.HostID + ": " + strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out), "AM_AGY_HOOK_MISSING")))
	}
	changed, err := a.UpdateFile(ctx, hooks, mergeHooks)
	if err != nil {
		return false, err
	}
	c, err := a.UpdateFile(ctx, settings, mergeSettings)
	if err != nil {
		return false, err
	}
	changed = changed || c
	slog.Info("remote agy hooks installed", "host", a.Fence.HostID, "dispatcher", dispatcher, "changed", changed)
	return changed, nil
}
