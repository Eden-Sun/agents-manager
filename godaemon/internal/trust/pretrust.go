package trust

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	LocalHost          = "local"
	RemoteBudget       = 8 * time.Second
	localRaceAttempts  = 3
	remoteRaceAttempts = 2
	maxStoreBytes      = 16 << 20

	ResolveSymlinkSH = "while [ -L \"$F\" ]; do\n" +
		"_R=$(readlink -f -- \"$F\" 2>/dev/null || realpath -- \"$F\" 2>/dev/null || true)\n" +
		"if [ -n \"$_R\" ]; then F=\"$_R\"; break; fi\n" +
		"_T=$(readlink -- \"$F\" 2>/dev/null || true)\n" +
		"_P=\"\"\n" +
		"case \"$_T\" in\n" +
		"/*) _P=\"$_T\" ;;\n" +
		"?*) _D=$(cd -P -- \"$(dirname -- \"$F\")\" 2>/dev/null && cd -P -- \"$(dirname -- \"$_T\")\" 2>/dev/null && pwd -P)\n" +
		"[ -n \"$_D\" ] && _P=\"$_D/$(basename -- \"$_T\")\" ;;\n" +
		"esac\n" +
		"[ -n \"$_P\" ] && [ \"$_P\" != \"$F\" ] || break\n" +
		"F=\"$_P\"\n" +
		"done\n"
)

var ErrMissingDeps = errors.New("trust: missing deps")

type Hosts interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type Deps struct {
	LocalFS     ports.LocalFS
	HostExec    ports.HostExecPort
	Hosts       Hosts
	IdentityEnv func(ctx context.Context, host, name string) (map[string]string, bool)
	LocalHome   func() (string, error)
	Clock       ports.Clock
	Budget      time.Duration
}

type Service struct {
	d  Deps
	mu sync.Mutex
}

func New(d Deps) (*Service, error) {
	if d.LocalFS == nil || d.LocalHome == nil || d.Clock == nil {
		return nil, ErrMissingDeps
	}
	if d.Budget <= 0 {
		d.Budget = RemoteBudget
	}
	return &Service{d: d}, nil
}

func (s *Service) configEnv(ctx context.Context, bot db.Bot, host, home string) map[string]string {
	env := map[string]string{}
	if bot.Identity != nil && *bot.Identity != "" && s.d.IdentityEnv != nil {
		if id, ok := s.d.IdentityEnv(ctx, host, *bot.Identity); ok {
			for k, v := range id {
				env[k] = config.ExpandHome(v, home)
			}
		}
	}
	var own map[string]string
	if json.Unmarshal([]byte(bot.EnvJSON), &own) == nil {
		for k, v := range own {
			env[k] = config.ExpandHome(v, home)
		}
	}
	return env
}

func (s *Service) PretrustGrok(ctx context.Context, bot db.Bot, host, cwd string) []string {
	cwd = strings.TrimSpace(cwd)
	if bot.Kind != "grok" || cwd == "" {
		return nil
	}
	if host == LocalHost {
		return s.local(ctx, bot, cwd)
	}
	return s.remote(ctx, bot, host, cwd)
}

func (s *Service) canonical(ctx context.Context, path string) string {
	if c, err := s.d.LocalFS.Canonicalize(ctx, path); err == nil {
		return c
	}
	return path
}

func (s *Service) local(ctx context.Context, bot db.Bot, cwd string) []string {
	home, err := s.d.LocalHome()
	if err != nil || home == "" {
		return []string{"no home directory; cannot pre-trust the working directory"}
	}
	store := GrokStorePath(s.configEnv(ctx, bot, LocalHost, home), home)
	if _, err := s.MarkTrustedLocal(ctx, store, []string{s.canonical(ctx, cwd)}); err != nil {
		return []string{fmt.Sprintf("%s: %v", store, err)}
	}
	return nil
}

func (s *Service) resolve(ctx context.Context, path string) string {
	if c, err := s.d.LocalFS.Canonicalize(ctx, path); err == nil {
		return c
	}
	dest, err := s.d.LocalFS.Readlink(ctx, path)
	if err != nil {
		return path
	}
	if filepath.IsAbs(dest) {
		return dest
	}
	return filepath.Join(filepath.Dir(path), dest)
}

func (s *Service) read(ctx context.Context, path string) (string, error) {
	raw, err := s.d.LocalFS.ReadFile(ctx, path, maxStoreBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	return string(raw), nil
}

func (s *Service) MarkTrustedLocal(ctx context.Context, store string, paths []string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	target := s.resolve(ctx, store)
	now := s.d.Clock.Now().Unix()
	for range localRaceAttempts {
		existing, err := s.read(ctx, target)
		if err != nil {
			return false, err
		}
		next, changed, err := GrokMerge(existing, paths, now)
		if err != nil || !changed {
			return false, err
		}
		again, err := s.read(ctx, target)
		if err != nil {
			return false, err
		}
		if again != existing {
			continue
		}
		mode := fs.FileMode(0o600)
		if st, err := s.d.LocalFS.Stat(ctx, target); err == nil {
			mode = st.Mode().Perm()
		}
		if err := s.d.LocalFS.MkdirAll(ctx, filepath.Dir(target), 0o700); err != nil {
			return false, err
		}
		if err := s.d.LocalFS.WriteFileAtomic(ctx, target, []byte(next), mode); err != nil {
			return false, fmt.Errorf("writing %s: %w", target, err)
		}
		slog.Info("pre-trusted agent workspace directories", "kind", "grok", "store", store, "paths", paths)
		return true, nil
	}
	return false, fmt.Errorf("%s kept changing while updating it", store)
}

func RemoteReadScript(storeQ string, paths []string) string {
	var b strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&b, "P=%s\nC=$(cd -- \"$P\" 2>/dev/null && pwd -P)\n[ -n \"$C\" ] || C=$P\nprintf 'AM_P=%%s\\n' \"$C\"\n", hosts.SHQuote(p))
	}
	fmt.Fprintf(&b, "F=%s\n%sif [ -f \"$F\" ]; then printf 'AM_SUM=%%s\\n' \"$(cksum < \"$F\")\"; cat \"$F\"; else printf 'AM_SUM=missing\\n'; fi\n", storeQ, ResolveSymlinkSH)
	return b.String()
}

func RemoteWriteScript(storeQ, sumQ, body string) string {
	delim := "AM_TRUST_EOF"
	for strings.Contains(body, delim) {
		delim += "_"
	}
	return "set -e\numask 077\nF=" + storeQ + "\n" + ResolveSymlinkSH +
		"D=$(dirname \"$F\")\nmkdir -p \"$D\"\ncur=missing\nif [ -f \"$F\" ]; then cur=$(cksum < \"$F\"); fi\n" +
		"if [ \"$cur\" != " + sumQ + " ]; then printf 'AM_TRUST_CHANGED\\n'; exit 0; fi\n" +
		"T=\"$D/.$(basename \"$F\").am-trust.$$.tmp\"\ntrap 'rm -f \"$T\"' EXIT\ncat > \"$T\" <<'" + delim + "'\n" + body + "\n" + delim + "\n" +
		"if [ -f \"$F\" ]; then chmod \"$(stat -c %a \"$F\" 2>/dev/null || stat -f %Lp \"$F\")\" \"$T\" 2>/dev/null || true; fi\n" +
		"mv -f \"$T\" \"$F\"\nprintf 'AM_TRUST_OK\\n'\n"
}

func ParseRemoteRead(out string, want int) ([]string, string, string, error) {
	var paths []string
	rest := out
	for {
		line, tail, _ := strings.Cut(rest, "\n")
		if p, ok := strings.CutPrefix(line, "AM_P="); ok {
			paths = append(paths, p)
			rest = tail
			continue
		}
		sum, ok := strings.CutPrefix(line, "AM_SUM=")
		if !ok {
			return nil, "", "", fmt.Errorf("unexpected reply while reading the trust store: %s", strings.TrimSpace(out))
		}
		if len(paths) != want {
			return nil, "", "", fmt.Errorf("expected %d remote paths, got %d: %s", want, len(paths), strings.TrimSpace(out))
		}
		return paths, sum, tail, nil
	}
}

func (s *Service) exec(ctx context.Context, fence ports.HostFence, script string) (string, error) {
	res, err := s.d.HostExec.Exec(ctx, fence, script, nil)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("remote script exited %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return res.Stdout, nil
}

func (s *Service) remote(ctx context.Context, bot db.Bot, host, cwd string) []string {
	if s.d.Hosts == nil || s.d.HostExec == nil {
		return []string{fmt.Sprintf("%s: remote pre-trust is not wired", host)}
	}
	ctx, cancel := context.WithTimeout(ctx, s.d.Budget)
	defer cancel()
	done := make(chan []string, 1)
	go func() { done <- s.remoteJob(ctx, bot, host, cwd) }()
	select {
	case errs := <-done:
		return errs
	case <-ctx.Done():
		return []string{fmt.Sprintf("%s: pre-trusting the working directory took longer than %ds; left to the trust dialog", host, int(s.d.Budget/time.Second))}
	}
}

func (s *Service) remoteJob(ctx context.Context, bot db.Bot, host, cwd string) []string {
	fence, err := s.d.Hosts.Fence(ctx, ports.HostID(host))
	if err != nil || fence == nil {
		return []string{fmt.Sprintf("unknown host `%s`", host)}
	}
	home, err := s.d.Hosts.Home(ctx, *fence)
	if err != nil {
		return []string{fmt.Sprintf("%s: cannot resolve the remote home: %v", host, err)}
	}
	store := GrokStorePath(s.configEnv(ctx, bot, host, home), home)
	if _, err := s.MarkTrustedRemote(ctx, *fence, store, []string{cwd}); err != nil {
		return []string{fmt.Sprintf("%s:%s: %v", host, store, err)}
	}
	return nil
}

func (s *Service) MarkTrustedRemote(ctx context.Context, fence ports.HostFence, store string, paths []string) (bool, error) {
	f := hosts.SHQuote(store)
	now := s.d.Clock.Now().Unix()
	for range remoteRaceAttempts {
		out, err := s.exec(ctx, fence, RemoteReadScript(f, paths))
		if err != nil {
			return false, err
		}
		real, sum, existing, err := ParseRemoteRead(out, len(paths))
		if err != nil {
			return false, fmt.Errorf("reading %s: %w", store, err)
		}
		seen := map[string]bool{}
		var uniq []string
		for _, p := range real {
			if !seen[p] {
				seen[p] = true
				uniq = append(uniq, p)
			}
		}
		sort.Strings(uniq)
		next, changed, err := GrokMerge(existing, uniq, now)
		if err != nil || !changed {
			return false, err
		}
		out, err = s.exec(ctx, fence, RemoteWriteScript(f, hosts.SHQuote(sum), strings.TrimSuffix(next, "\n")))
		if err != nil {
			return false, err
		}
		if strings.Contains(out, "AM_TRUST_OK") {
			slog.Info("pre-trusted agent workspace directories on the remote", "host", fence.HostID, "kind", "grok", "store", store, "paths", uniq)
			return true, nil
		}
		if !strings.Contains(out, "AM_TRUST_CHANGED") {
			return false, fmt.Errorf("writing %s did not confirm: %s", store, strings.TrimSpace(out))
		}
	}
	return false, fmt.Errorf("%s kept changing while pre-trusting it", store)
}
