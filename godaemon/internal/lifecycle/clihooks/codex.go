package clihooks

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	CodexHookSH = "codex-hook.sh"
	localHost   = "local"
)

type Codex struct {
	FS       ports.LocalFS
	DataDir  string
	Instance string
}

func LocalStopCommand(dataDir string) string {
	return hosts.SHQuote(filepath.Join(dataDir, CodexHookSH))
}

func codexGate(instance string) string {
	if instance != "" {
		return "[ \"${AM_INSTANCE:-}\" = " + hosts.SHQuote(instance) + " ] || exit 0\n"
	}
	return "[ -z \"${AM_INSTANCE:-}\" ] || exit 0\n"
}

func LocalDispatchSH(dataDir, instance string) string {
	return "#!/bin/sh\n" +
		"# agents-manager codex dispatcher (local). Installed by the daemon; no-op outside daemon panes.\n" +
		"[ -n \"$AM_BOT_ID\" ] && [ -n \"$AM_HOOK_TOKEN\" ] || exit 0\n" +
		"[ -z \"${AM_CHILD_OF:-}\" ] || exit 0\n" +
		"[ -n \"$AM_DAEMON_EXE\" ] && [ -n \"$AM_PORT\" ] || exit 0\n" +
		codexGate(instance) +
		"exec \"$AM_DAEMON_EXE\" hook codex --bot \"$AM_BOT_ID\" --port \"$AM_PORT\" --data-dir " + hosts.SHQuote(dataDir) + "\n"
}

func RemoteDispatchSH(remoteRoot, instance string) string {
	root := strings.TrimRight(remoteRoot, "/")
	return "#!/bin/sh\n" +
		"# agents-manager codex dispatcher (remote). Installed by the daemon; no-op outside daemon panes.\n" +
		"[ -n \"$AM_BOT_ID\" ] && [ -n \"$AM_HOOK_TOKEN\" ] || exit 0\n" +
		"[ -z \"${AM_CHILD_OF:-}\" ] || exit 0\n" +
		codexGate(instance) +
		"H=\"$HOME/" + root + "/bots/$AM_BOT_ID/hook.sh\"\n" +
		"[ -x \"$H\" ] || exit 0\n" +
		"exec \"$H\" codex \"$AM_BOT_ID\" -\n"
}

func WriteRemoteDispatcherScript(path, text string) string {
	delim := "AM_CODEX_DISPATCH_EOF"
	for strings.Contains(text, delim) {
		delim += "_"
	}
	return "set -e\numask 077\nW=" + hosts.SHQuote(path) + "\nmkdir -p \"$(dirname \"$W\")\"\nWT=$(mktemp \"$W.tmp.XXXXXX\")\ntrap 'rm -f \"$WT\"' EXIT\ncat > \"$WT\" <<'" + delim + "'\n" + text + delim + "\nchmod 700 \"$WT\"\nmv -f \"$WT\" \"$W\"\nprintf 'AM_CODEX_DISPATCH_OK\\n'\n"
}

var (
	homeLocksMu sync.Mutex
	homeLocks   = map[string]*sync.Mutex{}
)

func HomeLock(host, codexHome string) *sync.Mutex {
	homeLocksMu.Lock()
	defer homeLocksMu.Unlock()
	key := host + "\n" + codexHome
	m, ok := homeLocks[key]
	if !ok {
		m = &sync.Mutex{}
		homeLocks[key] = m
	}
	return m
}

func (c Codex) LockHome(ctx context.Context, host, codexHome string) (func(), error) {
	m := HomeLock(host, codexHome)
	done := make(chan struct{})
	go func() {
		m.Lock()
		close(done)
	}()
	select {
	case <-done:
		return m.Unlock, nil
	case <-ctx.Done():
		go func() {
			<-done
			m.Unlock()
		}()
		return nil, ctx.Err()
	}
}

func (c Codex) readOrEmpty(ctx context.Context, path string) string {
	b, err := c.FS.ReadFile(ctx, path, maxConfigBytes)
	if err != nil {
		return ""
	}
	return string(b)
}

func hooksAndConfig(home string) (string, string) {
	return filepath.Join(home, "hooks.json"), filepath.Join(home, "config.toml")
}

func (c Codex) StopHookStatus(ctx context.Context, home, command string) (codexhook.StopHookStatus, error) {
	hooks, config := hooksAndConfig(home)
	status, _, err := codexhook.StopHookStatusIn(c.readOrEmpty(ctx, hooks), c.readOrEmpty(ctx, config), hooks, command)
	return status, err
}

func (c Codex) GuardStatus(ctx context.Context, home string, desired codexhook.FailurePolicy) (codexhook.GuardStatus, error) {
	hooks, config := hooksAndConfig(home)
	return codexhook.GuardStatusIn(c.readOrEmpty(ctx, hooks), c.readOrEmpty(ctx, config), hooks, codexhook.GuardLocalCommand(c.DataDir), desired)
}

func (c Codex) backup(ctx context.Context, path, suffix string) error {
	b, err := c.FS.ReadFile(ctx, path, maxConfigBytes)
	if err != nil {
		return errors.New("backing up " + path + ": " + err.Error())
	}
	return c.FS.WriteFileAtomic(ctx, path+suffix, b, 0o600)
}

func (c Codex) exists(ctx context.Context, path string) bool {
	_, err := c.FS.Stat(ctx, path)
	return err == nil
}

func jsonEqual(a, b string) (bool, error) {
	x, err := serdejson.DecodeAny(a)
	if err != nil {
		return false, err
	}
	y, err := serdejson.DecodeAny(b)
	if err != nil {
		return false, err
	}
	return sameValue(x, y), nil
}

func (c Codex) installObservations(ctx context.Context, home, command string, force bool) error {
	hooks, config := hooksAndConfig(home)
	oldBytes, err := c.FS.ReadFile(ctx, hooks, maxConfigBytes)
	if err != nil {
		return err
	}
	old := string(oldBytes)
	merged, positions, err := codexhook.ObservationMerge(old, command)
	if err != nil {
		return err
	}
	oldConfig := c.readOrEmpty(ctx, config)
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
	stamp := ".am-observe-bak-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if c.exists(ctx, hooks) {
		if err := c.backup(ctx, hooks, stamp); err != nil {
			return err
		}
	}
	if c.exists(ctx, config) {
		if err := c.backup(ctx, config, stamp); err != nil {
			return err
		}
	}
	if _, err := UpdateFile(ctx, c.FS, config, func(cur string) (string, bool, error) {
		return codexhook.ObservationTrust(cur, hooks, command, positions, force)
	}); err != nil {
		return err
	}
	_, err = UpdateFile(ctx, c.FS, hooks, func(cur string) (string, bool, error) {
		next, current, err := codexhook.ObservationMerge(cur, command)
		if err != nil {
			return "", false, err
		}
		if !slices.Equal(current, positions) {
			return "", false, errors.New("hook positions changed during install")
		}
		return next, cur != next, nil
	})
	return err
}

func (c Codex) InstallLocal(ctx context.Context, codexHome string) (bool, error) {
	if err := c.FS.MkdirAll(ctx, c.DataDir, 0o700); err != nil {
		return false, err
	}
	if err := WriteAtomic(ctx, c.FS, filepath.Join(c.DataDir, CodexHookSH), LocalDispatchSH(c.DataDir, c.Instance), 0o700); err != nil {
		return false, errors.New("writing local codex dispatcher: " + err.Error())
	}
	command := LocalStopCommand(c.DataDir)
	status, err := c.StopHookStatus(ctx, codexHome, command)
	if err != nil {
		return false, err
	}
	trusted := status == codexhook.StopTrusted
	if trusted {
		if err := c.installObservations(ctx, codexHome, command, false); err != nil {
			return false, err
		}
	}
	return trusted, nil
}

func canonicalGroupPresent(existing, command string) (int, bool, error) {
	merged, err := codexhook.MergeHooksJSON(existing, command)
	if err != nil {
		return 0, false, err
	}
	if merged.MergedJSON != nil {
		return 0, false, nil
	}
	return merged.GroupIndex, true, nil
}

func withoutCanonicalGroup(existing string, idx int) (string, error) {
	v, err := serdejson.DecodeAny(existing)
	if err != nil {
		return "", errors.New("invalid JSON in hooks.json")
	}
	root, _ := v.(map[string]any)
	hooks, _ := root["hooks"].(map[string]any)
	stop, ok := hooks["Stop"].([]any)
	if !ok {
		return "", errors.New("hooks.json hooks.Stop must be an array")
	}
	if idx+1 == len(stop) {
		stop = stop[:idx]
	} else {
		g, _ := stop[idx].(map[string]any)
		if g == nil {
			g = map[string]any{}
			stop[idx] = g
		}
		g["hooks"] = []any{}
	}
	hooks["Stop"] = stop
	return serdejson.MarshalPrettyString(root)
}

func (c Codex) RemoveLocal(ctx context.Context, codexHome, command string) (bool, error) {
	hooks, config := hooksAndConfig(codexHome)
	existingBytes, err := c.FS.ReadFile(ctx, hooks, maxConfigBytes)
	if err != nil {
		return false, nil
	}
	observed, positions, err := codexhook.ObservationRemove(string(existingBytes), command)
	if err != nil {
		return false, err
	}
	if observed != "" {
		stamp := ".am-observe-bak-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		if err := c.backup(ctx, hooks, stamp); err != nil {
			return false, err
		}
		if _, err := UpdateFile(ctx, c.FS, hooks, func(cur string) (string, bool, error) {
			updated, actual, err := codexhook.ObservationRemove(cur, command)
			if err != nil {
				return "", false, err
			}
			if !slices.Equal(actual, positions) {
				return "", false, errors.New("hook positions changed during removal")
			}
			return updated, updated != "", nil
		}); err != nil {
			return false, err
		}
		if c.exists(ctx, config) {
			if err := c.backup(ctx, config, stamp); err != nil {
				return false, err
			}
			if _, err := UpdateFile(ctx, c.FS, config, func(cur string) (string, bool, error) {
				return codexhook.ObservationRemoveTrust(cur, hooks, positions)
			}); err != nil {
				return false, err
			}
		}
	}
	b, err := c.FS.ReadFile(ctx, hooks, maxConfigBytes)
	if err != nil {
		return false, err
	}
	idx, ok, err := canonicalGroupPresent(string(b), command)
	if err != nil || !ok {
		return false, err
	}
	key := codexhook.StateKey(hooks, "stop", idx)
	stamp := ".am-bak-" + strconv.FormatInt(time.Now().Unix(), 10)
	if err := c.backup(ctx, hooks, stamp); err != nil {
		return false, err
	}
	if _, err := UpdateFile(ctx, c.FS, hooks, func(cur string) (string, bool, error) {
		i, ok, err := canonicalGroupPresent(cur, command)
		if err != nil || !ok {
			return "", false, err
		}
		out, err := withoutCanonicalGroup(cur, i)
		return out, err == nil, err
	}); err != nil {
		return false, err
	}
	after, err := c.FS.ReadFile(ctx, hooks, maxConfigBytes)
	if err != nil {
		return false, err
	}
	if _, still, err := canonicalGroupPresent(string(after), command); err != nil {
		return false, err
	} else if still {
		return false, errors.New("codex Stop handler is still registered after the removal write")
	}
	if text, err := c.FS.ReadFile(ctx, config, maxConfigBytes); err == nil {
		if _, changed, err := codexhook.TrustRemoveEdit(string(text), key); err != nil {
			return false, err
		} else if changed {
			if err := c.backup(ctx, config, stamp); err != nil {
				return false, err
			}
			if _, err := UpdateFile(ctx, c.FS, config, func(cur string) (string, bool, error) {
				return codexhook.TrustRemoveEdit(cur, key)
			}); err != nil {
				return false, err
			}
		}
	}
	return true, nil
}

func (c Codex) ReconcileLocalKept(ctx context.Context, codexHome, command string, keepTrusted bool) (bool, error) {
	status, err := c.StopHookStatus(ctx, codexHome, command)
	if err != nil {
		return false, err
	}
	if status == codexhook.StopTrusted && keepTrusted {
		return true, nil
	}
	_, err = c.RemoveLocal(ctx, codexHome, command)
	return false, err
}

func (c Codex) ReconcileLocal(ctx context.Context, codexHome string, keepTrusted bool) error {
	_, err := c.ReconcileLocalKept(ctx, codexHome, LocalStopCommand(c.DataDir), keepTrusted)
	return err
}

var (
	guardSeenMu sync.Mutex
	guardSeen   = map[[2]string]string{}
)

func RecordGuard(host, codexHome, status string) {
	guardSeenMu.Lock()
	defer guardSeenMu.Unlock()
	guardSeen[[2]string{host, codexHome}] = status
}

func GuardSeen() map[[2]string]string {
	guardSeenMu.Lock()
	defer guardSeenMu.Unlock()
	out := make(map[[2]string]string, len(guardSeen))
	for k, v := range guardSeen {
		out[k] = v
	}
	return out
}

func noteGuard(host, codexHome, label string) {
	RecordGuard(host, codexHome, label)
	if label != string(codexhook.StopTrusted) {
		slog.Warn(codexhook.GuardNotEffective+": trust the hooks in Settings → Codex hook trust", "host", host, "codex_home", codexHome, "status", label)
	}
}

func (c Codex) ObserveLocal(ctx context.Context, codexHome string) {
	label := "unavailable"
	if st, err := c.GuardStatus(ctx, codexHome, codexhook.PolicyNone); err == nil {
		label = codexhook.StatusLabel(st.Trust)
	}
	noteGuard(localHost, codexHome, label)
}

func (c Codex) InstallAndTrustGuard(ctx context.Context, codexHome string, desired codexhook.FailurePolicy) error {
	hooks, config := hooksAndConfig(codexHome)
	command := codexhook.GuardLocalCommand(c.DataDir)
	plan, _, err := codexhook.GuardPlanInstall(c.readOrEmpty(ctx, hooks), command, desired)
	if err != nil {
		return err
	}
	if _, err := UpdateFile(ctx, c.FS, config, func(cur string) (string, bool, error) {
		return plan.TrustConfig(cur, hooks, command)
	}); err != nil {
		return err
	}
	if _, err := UpdateFile(ctx, c.FS, hooks, func(cur string) (string, bool, error) {
		return plan.CommitHooks(cur, command)
	}); err != nil {
		return err
	}
	st, err := c.GuardStatus(ctx, codexHome, desired)
	if err != nil {
		return err
	}
	return codexhook.VerifyGuardInstall(st)
}

func (c Codex) InstallAndTrustLocal(ctx context.Context, codexHome string, guard codexhook.FailurePolicy) error {
	if err := c.FS.MkdirAll(ctx, c.DataDir, 0o700); err != nil {
		return err
	}
	if err := c.FS.MkdirAll(ctx, codexHome, 0o700); err != nil {
		return err
	}
	if err := WriteAtomic(ctx, c.FS, filepath.Join(c.DataDir, CodexHookSH), LocalDispatchSH(c.DataDir, c.Instance), 0o700); err != nil {
		return err
	}
	hooks, config := hooksAndConfig(codexHome)
	command := LocalStopCommand(c.DataDir)
	merged, err := codexhook.MergeHooksJSON(c.readOrEmpty(ctx, hooks), command)
	if err != nil {
		return err
	}
	key := codexhook.StateKey(hooks, "stop", merged.GroupIndex)
	hash := codexhook.TrustHash("stop", command)
	if c.exists(ctx, config) {
		if err := c.backup(ctx, config, ".am-bak-"+strconv.FormatInt(time.Now().Unix(), 10)); err != nil {
			return err
		}
	}
	if err := c.InstallAndTrustGuard(ctx, codexHome, guard); err != nil {
		return err
	}
	if _, err := UpdateFile(ctx, c.FS, config, func(cur string) (string, bool, error) {
		return codexhook.TrustEdit(cur, key, hash)
	}); err != nil {
		return err
	}
	if _, err := UpdateFile(ctx, c.FS, hooks, func(cur string) (string, bool, error) {
		m, err := codexhook.MergeHooksJSON(cur, command)
		if err != nil || m.MergedJSON == nil {
			return "", false, err
		}
		return *m.MergedJSON, true, nil
	}); err != nil {
		return err
	}
	if err := c.FS.Chmod(ctx, hooks, 0o600); err != nil {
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

func GuardHealth() map[string]any {
	seen := GuardSeen()
	keys := make([][2]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b [2]string) int {
		if c := strings.Compare(a[0], b[0]); c != 0 {
			return c
		}
		return strings.Compare(a[1], b[1])
	})
	notEffective := []any{}
	for _, k := range keys {
		if s := seen[k]; s != string(codexhook.StopTrusted) {
			notEffective = append(notEffective, map[string]any{"host": k[0], "codex_home": k[1], "status": s, "message": codexhook.GuardNotEffective})
		}
	}
	status := "ok"
	if len(notEffective) > 0 {
		status = "not_effective"
	}
	return map[string]any{"status": status, "checked": len(seen), "not_effective": notEffective}
}
