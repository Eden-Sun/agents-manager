package preview

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

type Env interface {
	Spawn(ctx context.Context, targetPane, cwd, cmd string) (string, error)
	PaneAlive(ctx context.Context, paneID string) *bool
	PaneTail(ctx context.Context, paneID string) string
	ClosePane(ctx context.Context, paneID string) bool
	PortListening(ctx context.Context, port uint16) bool
	PortState(ctx context.Context, port uint16) *bool
	PortReleased(ctx context.Context, port uint16) bool
	ScanServers(ctx context.Context, roots []string) ([]ViteProc, bool)
	PaneListeners(ctx context.Context, paneID string) ([]Listener, bool)
	RepoKey(ctx context.Context, dir string) (RepoKey, bool)
}

func boolPtr(b bool) *bool { return &b }

const (
	remoteSplit = "__AGM_PREVIEW_SPLIT__"
)

type RemoteShell interface {
	Run(ctx context.Context, script string) (string, bool)
}

type RemoteEnv struct {
	Shell RemoteShell
}

var ErrRemoteSpawnUnsupported = errors.New("remote_spawn_unsupported")

func ScanScript() string {
	return fmt.Sprintf("ps -axo pid=,command= 2>/dev/null; echo %s; lsof -nP -iTCP -sTCP:LISTEN -Fpn 2>/dev/null; echo %s; "+
		"p=$(lsof -nP -iTCP -sTCP:LISTEN -t 2>/dev/null | sort -u | tr '\\n' ',' | sed 's/,$//'); "+
		"[ -n \"$p\" ] && lsof -nP -a -d cwd -p \"$p\" -Fpn 2>/dev/null; true", remoteSplit, remoteSplit)
}

func ParseScan(out string, roots []string) ([]ViteProc, bool) {
	parts := strings.SplitN(out, remoteSplit, 4)
	if len(parts) < 3 {
		return nil, false
	}
	ps, listen, cwd := parts[0], parts[1], parts[2]
	ports := ParseLsof(listen)
	if len(ports) == 0 {
		return []ViteProc{}, true
	}
	return JoinServers(ports, ParseLsofCwd(cwd), ParsePSCommands(ps), roots, -1), true
}

func PortScript(port uint16) string {
	return fmt.Sprintf("lsof -nP -iTCP:%d -sTCP:LISTEN -t 2>/dev/null; true", port)
}

func RepoScript(dir string) string {
	q := hosts.SHQuote(dir)
	return fmt.Sprintf("cd %s 2>/dev/null || exit 0; c=$(git rev-parse --git-common-dir 2>/dev/null) || exit 0; "+
		"(cd \"$c\" 2>/dev/null && pwd -P); echo %s; git config --get remote.origin.url 2>/dev/null; true", q, remoteSplit)
}

func ParseRepo(out string) (RepoKey, bool) {
	common, origin, ok := strings.Cut(out, remoteSplit)
	if !ok {
		return RepoKey{}, false
	}
	common = strings.TrimFunc(common, isRustWhitespace)
	if !strings.HasPrefix(common, "/") {
		return RepoKey{}, false
	}
	k := RepoKey{Common: common}
	if o := strings.TrimFunc(origin, isRustWhitespace); o != "" {
		k.Origin, k.HasOrigin = o, true
	}
	return k, true
}

func (e RemoteEnv) Spawn(context.Context, string, string, string) (string, error) {
	return "", ErrRemoteSpawnUnsupported
}

func (e RemoteEnv) PaneAlive(context.Context, string) *bool { return nil }

func (e RemoteEnv) PaneTail(context.Context, string) string { return "" }

func (e RemoteEnv) ClosePane(context.Context, string) bool { return false }

func (e RemoteEnv) PortListening(ctx context.Context, port uint16) bool {
	s := e.PortState(ctx, port)
	return s != nil && *s
}

func (e RemoteEnv) PortState(ctx context.Context, port uint16) *bool {
	if e.Shell == nil {
		return nil
	}
	out, ok := e.Shell.Run(ctx, PortScript(port))
	if !ok {
		return nil
	}
	return boolPtr(strings.TrimFunc(out, isRustWhitespace) != "")
}

func (e RemoteEnv) PortReleased(ctx context.Context, port uint16) bool {
	s := e.PortState(ctx, port)
	return s != nil && !*s
}

func (e RemoteEnv) ScanServers(ctx context.Context, roots []string) ([]ViteProc, bool) {
	if e.Shell == nil {
		return nil, false
	}
	out, ok := e.Shell.Run(ctx, ScanScript())
	if !ok {
		return nil, false
	}
	return ParseScan(out, roots)
}

func (e RemoteEnv) PaneListeners(context.Context, string) ([]Listener, bool) { return nil, false }

func (e RemoteEnv) RepoKey(ctx context.Context, dir string) (RepoKey, bool) {
	if e.Shell == nil {
		return RepoKey{}, false
	}
	out, ok := e.Shell.Run(ctx, RepoScript(dir))
	if !ok {
		return RepoKey{}, false
	}
	return ParseRepo(out)
}

func RemoteSameDirs(base string, scan []ViteProc) []string {
	roots := []string{base}
	v := []string{base}
	for _, p := range scan {
		if !UnderAny(p.Cwd, roots) {
			continue
		}
		dup := false
		for _, d := range v {
			if pathEq(d, p.Cwd) {
				dup = true
				break
			}
		}
		if !dup {
			v = append(v, p.Cwd)
		}
	}
	return v
}
