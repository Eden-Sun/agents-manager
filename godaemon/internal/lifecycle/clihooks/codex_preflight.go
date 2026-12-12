package clihooks

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
)

func (c RemoteCodex) preflightTrust(ctx context.Context, codexHome, root string, policy codexhook.FailurePolicy) error {
	home, err := c.Home(ctx)
	if err != nil {
		return err
	}
	root = strings.TrimRight(root, "/")
	command := hosts.SHQuote(home + "/" + root + "/" + CodexHookSH)
	guard := codexhook.GuardRemoteCommand(home + "/" + root + "/" + killguard.RemoteSH)
	hooksPath, configPath := remoteHooksAndConfig(codexHome)
	hooks, err := c.ReadText(ctx, hooksPath)
	if err != nil {
		return err
	}
	config, err := c.ReadText(ctx, configPath)
	if err != nil {
		return err
	}
	plan, guardHooks, err := codexhook.GuardPlanInstall(hooks, guard, policy)
	if err != nil {
		return err
	}
	if guardHooks != nil {
		hooks = *guardHooks
		if err := checkRemoteReadSize(hooksPath, hooks); err != nil {
			return err
		}
	}
	next, changed, err := plan.TrustConfig(config, hooksPath, guard)
	if err != nil {
		return err
	}
	if changed {
		config = next
		if err := checkRemoteReadSize(configPath, config); err != nil {
			return err
		}
	}
	stop, err := codexhook.MergeHooksJSON(hooks, command)
	if err != nil {
		return err
	}
	if stop.MergedJSON != nil {
		hooks = *stop.MergedJSON
		if err := checkRemoteReadSize(hooksPath, hooks); err != nil {
			return err
		}
	}
	next, changed, err = codexhook.TrustEdit(config, codexhook.StateKey(hooksPath, "stop", stop.GroupIndex), codexhook.TrustHash("stop", command))
	if err != nil {
		return err
	}
	if changed {
		config = next
		if err := checkRemoteReadSize(configPath, config); err != nil {
			return err
		}
	}
	hooks, positions, err := codexhook.ObservationMerge(hooks, command)
	if err != nil {
		return err
	}
	if err := checkRemoteReadSize(hooksPath, hooks); err != nil {
		return err
	}
	next, changed, err = codexhook.ObservationTrust(config, hooksPath, command, positions, true)
	if err != nil {
		return err
	}
	if changed {
		return checkRemoteReadSize(configPath, next)
	}
	return nil
}
