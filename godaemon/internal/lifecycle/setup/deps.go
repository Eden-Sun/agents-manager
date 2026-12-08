package setup

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"log/slog"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const localHost = "local"

var logger = slog.Default()

type FS interface {
	ports.LocalFS
	MkdirAll(ctx context.Context, path string, perm fs.FileMode) error
}

type Host struct {
	Name       string
	Fence      ports.HostFence
	RemotePath string
}

type Hosts interface {
	Lookup(ctx context.Context, name string) (Host, bool)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
	DaemonURL(ctx context.Context, fence ports.HostFence, port uint16) (string, bool)
}

type AgentsConfig struct {
	InstructionsFile string
	Projects         map[string][]string
	UserTimeZone     string
}

const defaultUserTimeZone = "Asia/Taipei"

func (a AgentsConfig) TimeZone() string {
	if t := strings.TrimSpace(a.UserTimeZone); t != "" {
		return t
	}
	return defaultUserTimeZone
}

func (a AgentsConfig) GlobalFile() (string, bool) {
	return a.InstructionsFile, strings.TrimSpace(a.InstructionsFile) != ""
}

func (a AgentsConfig) ProjectFiles(id, label string) []string {
	all, ok := a.Projects[id]
	if !ok {
		all = a.Projects[label]
	}
	var out []string
	for _, p := range all {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return out
}

type Config interface {
	Agents(ctx context.Context) AgentsConfig
	CodexStopHook(ctx context.Context) bool
	Path() string
}

type CodexHooks interface {
	LockHome(ctx context.Context, host, codexHome string) (unlock func(), err error)
	ObserveLocal(ctx context.Context, codexHome string)
	InstallLocal(ctx context.Context, codexHome string) (trusted bool, err error)
	ReconcileLocal(ctx context.Context, codexHome string, keepTrusted bool) error
	ObserveRemote(ctx context.Context, fence ports.HostFence, codexHome, root string)
	InstallRemote(ctx context.Context, fence ports.HostFence, codexHome, root string) (trusted bool, err error)
	ReconcileRemote(ctx context.Context, fence ports.HostFence, codexHome, command string, keepTrusted bool) (kept bool, err error)
}

type CLIHooks interface {
	InstallLocalGrok(ctx context.Context, env map[string]string) error
	InstallLocalAgy(ctx context.Context) error
	InstallRemoteAgy(ctx context.Context, fence ports.HostFence, home *string) error
	MergeRemoteGrok(existing *string, dispatcher, guard string) string
}

type RemoteGuard interface {
	Script() string
	Signature(bot db.Bot, paths RemoteHookPaths, timeZone string) (file, signature string, ok bool)
	NoteStarted(ctx context.Context, fence ports.HostFence, paths RemoteHookPaths, bot db.Bot, timeZone string)
}

type Share interface {
	CageSettings(settings map[string]any, workspace string, env map[string]string)
	WriteRemotePrivateFile(ctx context.Context, fence ports.HostFence, dir, name string, data []byte) error
}

type Inbox interface {
	PushOpsAlert(ctx context.Context, key, botID string, payload map[string]any) (inserted bool, err error)
}

type Deps struct {
	FS               FS
	Exec             ports.HostExecPort
	Hosts            Hosts
	Config           Config
	DB               *sql.DB
	Clock            ports.Clock
	Events           ports.EventSink
	Meta             ports.RuntimeMeta
	Instance         string
	DaemonPATH       *string
	Identities       func(ctx context.Context, host string) []tools.Identity
	InstallLocalShim func(ctx context.Context, botDir string, names []string) (string, error)
	RoleOverlayEnv   func(ctx context.Context, bot db.Bot) (map[string]string, error)
	InterruptHook    func(ctx context.Context, host string) bool
	Codex            CodexHooks
	Hooks            CLIHooks
	Guard            RemoteGuard
	Share            Share
	Inbox            Inbox
}

func (d Deps) remoteRoot() string { return hosts.RemoteRootFor(d.Instance, d.Instance != "") }

func (d Deps) localFence(ctx context.Context) (ports.HostFence, error) {
	h, ok := d.Hosts.Lookup(ctx, localHost)
	if !ok {
		return ports.HostFence{}, unknownHost(localHost)
	}
	return h.Fence, nil
}

func (d Deps) localHome(ctx context.Context) (string, error) {
	fence, err := d.localFence(ctx)
	if err != nil {
		return "", err
	}
	return d.Hosts.Home(ctx, fence)
}

func unknownHost(name string) error { return errors.New("unknown host `" + name + "`") }

func (d Deps) lookup(ctx context.Context, name string) (Host, error) {
	h, ok := d.Hosts.Lookup(ctx, name)
	if !ok {
		return Host{}, unknownHost(name)
	}
	return h, nil
}

func (d Deps) sshExec(ctx context.Context, h Host, script string) (string, error) {
	res, err := d.Exec.Exec(ctx, h.Fence, script, nil)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", errors.New("ssh " + h.Name + " failed (exit " + strconv.Itoa(int(res.ExitCode)) + "): " + strings.TrimSpace(res.Stderr))
	}
	return res.Stdout, nil
}

func (d Deps) createPrivateDir(ctx context.Context, dir string) error {
	if err := d.FS.MkdirAll(ctx, dir, 0o700); err != nil {
		return err
	}
	if info, err := d.FS.Stat(ctx, dir); err == nil && info.Mode().Perm()&0o077 != 0 {
		return d.FS.Chmod(ctx, dir, 0o700)
	}
	return nil
}
