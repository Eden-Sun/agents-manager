package clihooks

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
)

func (c RemoteCodex) preflightTrust(ctx context.Context, codexHome, home, root string, policy codexhook.FailurePolicy) error {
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
	_, err = planObservations(hooksPath, configPath, hooks, config, command, true)
	return err
}

func planObservations(hooks, config, old, oldConfig, command string, force bool) ([]int, error) {
	merged, positions, err := codexhook.ObservationMerge(old, command)
	if err != nil {
		return nil, err
	}
	if !force {
		if err := codexhook.ObservationExistingTrust(old, oldConfig, hooks, command, positions); err != nil {
			return nil, err
		}
	}
	next, trustChanged, err := codexhook.ObservationTrust(oldConfig, hooks, command, positions, force)
	if err != nil {
		return nil, err
	}
	same, err := jsonEqual(old, merged)
	if err != nil || same && !trustChanged {
		return nil, err
	}
	if err := checkRemoteReadSize(hooks, merged); err != nil {
		return nil, err
	}
	if trustChanged {
		if err := checkRemoteReadSize(config, next); err != nil {
			return nil, err
		}
	}
	return positions, nil
}
