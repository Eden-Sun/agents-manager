package clihooks

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
)

type RemoteCodex struct {
	Remote
	Instance string
}

func remoteHooksAndConfig(home string) (string, string) {
	home = strings.TrimRight(home, "/")
	return home + "/hooks.json", home + "/config.toml"
}

func (c RemoteCodex) texts(ctx context.Context, codexHome string) (hooks, hooksText, configText string, err error) {
	hooks, config := remoteHooksAndConfig(codexHome)
	if hooksText, err = c.ReadText(ctx, hooks); err != nil {
		return "", "", "", err
	}
	configText, err = c.ReadText(ctx, config)
	return hooks, hooksText, configText, err
}

func (c RemoteCodex) StopHookStatus(ctx context.Context, codexHome, command string) (codexhook.StopHookStatus, error) {
	hooks, hooksText, configText, err := c.texts(ctx, codexHome)
	if err != nil {
		return "", err
	}
	status, _, err := codexhook.StopHookStatusIn(hooksText, configText, hooks, command)
	return status, err
}

func (c RemoteCodex) GuardStatus(ctx context.Context, codexHome, killGuardSH string, desired codexhook.FailurePolicy) (codexhook.GuardStatus, error) {
	hooks, hooksText, configText, err := c.texts(ctx, codexHome)
	if err != nil {
		return codexhook.GuardStatus{}, err
	}
	return codexhook.GuardStatusIn(hooksText, configText, hooks, codexhook.GuardRemoteCommand(killGuardSH), desired)
}

func (c RemoteCodex) Observe(ctx context.Context, codexHome, root string) {
	label := "unavailable"
	if home, err := c.Home(ctx); err == nil {
		guard := home + "/" + strings.TrimRight(root, "/") + "/" + killguard.RemoteSH
		if st, err := c.GuardStatus(ctx, codexHome, guard, codexhook.PolicyNone); err == nil {
			label = codexhook.StatusLabel(st.Trust)
		}
	}
	noteGuard(c.Fence.HostID, codexHome, label)
}

func remoteObserveBackup(hooks, config string) string {
	q, cfg := hosts.SHQuote(hooks), hosts.SHQuote(config)
	return "set -e\ncp -p " + q + " " + q + ".am-observe-bak-$(date +%s)\nif [ -f " + cfg + " ]; then cp -p " + cfg + " " + cfg + ".am-observe-bak-$(date +%s); fi\n"
}

func (c RemoteCodex) installObservations(ctx context.Context, codexHome, command string, force bool) error {
	hooks, old, oldConfig, err := c.texts(ctx, codexHome)
	if err != nil {
		return err
	}
	_, config := remoteHooksAndConfig(codexHome)
	merged, positions, err := codexhook.ObservationMerge(old, command)
	if err != nil {
		return err
	}
	if !force {
		if err := codexhook.ObservationExistingTrust(old, oldConfig, hooks, command, positions); err != nil {
			return err
		}
	}
	_, trustChanged, err := codexhook.ObservationTrust(oldConfig, hooks, command, positions, force)
	if err != nil {
		return err
	}
	same, err := jsonEqual(old, merged)
	if err != nil {
		return err
	}
	if same && !trustChanged {
		return nil
	}
	if _, err := c.run(ctx, remoteObserveBackup(hooks, config)); err != nil {
		return err
	}
	if _, err := c.UpdateFile(ctx, config, func(cur string) (string, bool, error) {
		return codexhook.ObservationTrust(cur, hooks, command, positions, force)
	}); err != nil {
		return err
	}
	_, err = c.UpdateFile(ctx, hooks, observationInstall(command, positions))
	return err
}

func observationInstall(command string, positions []int) MergeFunc {
	return func(cur string) (string, bool, error) {
		next, current, err := codexhook.ObservationMerge(cur, command)
		if err != nil {
			return "", false, err
		}
		if !slices.Equal(current, positions) {
			return "", false, errors.New("hook positions changed during install")
		}
		return next, cur != next, nil
	}
}

func observationRemoval(command string, positions []codexhook.ObservedSlot) MergeFunc {
	return func(cur string) (string, bool, error) {
		updated, actual, err := codexhook.ObservationRemove(cur, command)
		if err != nil {
			return "", false, err
		}
		if !slices.Equal(actual, positions) {
			return "", false, errors.New("hook positions changed during removal")
		}
		return updated, updated != "", nil
	}
}

func canonicalRemoval(command string) MergeFunc {
	return func(cur string) (string, bool, error) {
		i, ok, err := canonicalGroupPresent(cur, command)
		if err != nil || !ok {
			return "", false, err
		}
		out, err := withoutCanonicalGroup(cur, i)
		return out, err == nil, err
	}
}

func stopMerge(command string) MergeFunc {
	return func(cur string) (string, bool, error) {
		m, err := codexhook.MergeHooksJSON(cur, command)
		if err != nil || m.MergedJSON == nil {
			return "", false, err
		}
		return *m.MergedJSON, true, nil
	}
}

func (c RemoteCodex) writeDispatcher(ctx context.Context, root string) (home, command string, err error) {
	root = strings.TrimRight(root, "/")
	if home, err = c.Home(ctx); err != nil {
		return "", "", err
	}
	dispatcher := home + "/" + root + "/" + CodexHookSH
	out, err := c.run(ctx, WriteRemoteDispatcherScript(dispatcher, RemoteDispatchSH(root, c.Instance)))
	if err != nil {
		return "", "", err
	}
	if !strings.Contains(out, "AM_CODEX_DISPATCH_OK") {
		return "", "", errors.New("remote Codex dispatcher installation failed")
	}
	return home, hosts.SHQuote(dispatcher), nil
}

func (c RemoteCodex) Install(ctx context.Context, codexHome, root string) (bool, error) {
	_, command, err := c.writeDispatcher(ctx, root)
	if err != nil {
		return false, err
	}
	status, err := c.StopHookStatus(ctx, codexHome, command)
	if err != nil {
		return false, err
	}
	if status != codexhook.StopTrusted {
		return false, nil
	}
	if err := c.installObservations(ctx, codexHome, command, false); err != nil {
		return false, err
	}
	return true, nil
}

func (c RemoteCodex) backup(ctx context.Context, path, what string) error {
	q := hosts.SHQuote(path)
	out, err := c.run(ctx, "set -e\ncp -p "+q+" "+q+".am-bak-$(date +%s)\nprintf 'AM_BACKUP_OK\\n'\n")
	if err != nil {
		return err
	}
	if !strings.Contains(out, "AM_BACKUP_OK") {
		return errors.New("could not back up the remote " + what)
	}
	return nil
}

func (c RemoteCodex) Remove(ctx context.Context, codexHome, command string) (bool, error) {
	hooks, config := remoteHooksAndConfig(codexHome)
	existing, err := c.ReadText(ctx, hooks)
	if err != nil {
		return false, err
	}
	observed, positions, err := codexhook.ObservationRemove(existing, command)
	if err != nil {
		return false, err
	}
	if observed != "" {
		if _, err := c.run(ctx, remoteObserveBackup(hooks, config)); err != nil {
			return false, err
		}
		if _, err := c.UpdateFile(ctx, hooks, observationRemoval(command, positions)); err != nil {
			return false, err
		}
		if _, err := c.UpdateFile(ctx, config, func(cur string) (string, bool, error) {
			return codexhook.ObservationRemoveTrust(cur, hooks, positions)
		}); err != nil {
			return false, err
		}
	}
	if existing, err = c.ReadText(ctx, hooks); err != nil {
		return false, err
	}
	idx, ok, err := canonicalGroupPresent(existing, command)
	if err != nil || !ok {
		return false, err
	}
	key := codexhook.StateKey(hooks, "stop", idx)
	if err := c.backup(ctx, hooks, "hooks.json"); err != nil {
		return false, err
	}
	if _, err := c.UpdateFile(ctx, hooks, canonicalRemoval(command)); err != nil {
		return false, err
	}
	after, err := c.ReadText(ctx, hooks)
	if err != nil {
		return false, err
	}
	if _, still, err := canonicalGroupPresent(after, command); err != nil {
		return false, err
	} else if still {
		return false, errors.New("codex Stop handler is still registered after the removal write")
	}
	text, err := c.ReadText(ctx, config)
	if err != nil {
		return false, err
	}
	_, changed, err := codexhook.TrustRemoveEdit(text, key)
	if err != nil {
		return false, err
	}
	if !changed {
		return true, nil
	}
	if err := c.backup(ctx, config, "config.toml"); err != nil {
		return false, err
	}
	if _, err := c.UpdateFile(ctx, config, func(cur string) (string, bool, error) {
		return codexhook.TrustRemoveEdit(cur, key)
	}); err != nil {
		return false, err
	}
	return true, nil
}

func (c RemoteCodex) Reconcile(ctx context.Context, codexHome, command string, keepTrusted bool) (bool, error) {
	status, err := c.StopHookStatus(ctx, codexHome, command)
	if err != nil {
		return false, err
	}
	if status == codexhook.StopTrusted && keepTrusted {
		return true, nil
	}
	_, err = c.Remove(ctx, codexHome, command)
	return false, err
}

func (c RemoteCodex) installAndTrustGuard(ctx context.Context, codexHome, killGuardSH string, desired codexhook.FailurePolicy) error {
	out, err := c.run(ctx, WriteRemoteDispatcherScript(killGuardSH, killguard.RemoteScript()))
	if err != nil {
		return err
	}
	if !strings.Contains(out, "AM_CODEX_DISPATCH_OK") {
		return errors.New("remote kill-guard.sh installation failed")
	}
	hooks, config := remoteHooksAndConfig(codexHome)
	command := codexhook.GuardRemoteCommand(killGuardSH)
	existing, err := c.ReadText(ctx, hooks)
	if err != nil {
		return err
	}
	plan, _, err := codexhook.GuardPlanInstall(existing, command, desired)
	if err != nil {
		return err
	}
	if _, err := c.UpdateFile(ctx, config, func(cur string) (string, bool, error) {
		return plan.TrustConfig(cur, hooks, command)
	}); err != nil {
		return err
	}
	if _, err := c.UpdateFile(ctx, hooks, func(cur string) (string, bool, error) {
		return plan.CommitHooks(cur, command)
	}); err != nil {
		return err
	}
	st, err := c.GuardStatus(ctx, codexHome, killGuardSH, desired)
	if err != nil {
		return err
	}
	return codexhook.VerifyGuardInstall(st)
}

func (c RemoteCodex) InstallAndTrust(ctx context.Context, codexHome, root string, guard codexhook.FailurePolicy) error {
	if err := c.preflightTrust(ctx, codexHome, root, guard); err != nil {
		return err
	}
	home, command, err := c.writeDispatcher(ctx, root)
	if err != nil {
		return err
	}
	hooks, config := remoteHooksAndConfig(codexHome)
	existing, err := c.ReadText(ctx, hooks)
	if err != nil {
		return err
	}
	merged, err := codexhook.MergeHooksJSON(existing, command)
	if err != nil {
		return err
	}
	key := codexhook.StateKey(hooks, "stop", merged.GroupIndex)
	hash := codexhook.TrustHash("stop", command)
	q := hosts.SHQuote(config)
	if _, err := c.run(ctx, "[ -f "+q+" ] && cp -p "+q+" "+q+".am-bak-$(date +%s) || true"); err != nil {
		return err
	}
	if err := c.installAndTrustGuard(ctx, codexHome, home+"/"+strings.TrimRight(root, "/")+"/"+killguard.RemoteSH, guard); err != nil {
		return err
	}
	if _, err := c.UpdateFile(ctx, config, func(cur string) (string, bool, error) {
		return codexhook.TrustEdit(cur, key, hash)
	}); err != nil {
		return err
	}
	if _, err := c.UpdateFile(ctx, hooks, stopMerge(command)); err != nil {
		return err
	}
	if _, err := c.run(ctx, "chmod 600 "+hosts.SHQuote(hooks)); err != nil {
		return err
	}
	status, err := c.StopHookStatus(ctx, codexHome, command)
	if err != nil {
		return err
	}
	if status != codexhook.StopTrusted {
		return errors.New("codex Stop hook is not trusted after the write (check config.toml for a conflicting entry)")
	}
	return c.installObservations(ctx, codexHome, command, true)
}
