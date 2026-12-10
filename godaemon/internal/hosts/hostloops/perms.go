package hostloops

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

type Tightened struct {
	Tightened int
	Failed    int
}

func Count(out string) Tightened {
	var t Tightened
	for _, l := range strings.Split(out, "\n") {
		switch strings.TrimSpace(l) {
		case "AM_TIGHTENED":
			t.Tightened++
		case "AM_TIGHTEN_FAILED":
			t.Failed++
		}
	}
	return t
}

func TightenScript(root string) string {
	return "B=\"$HOME/" + root + "/bots\"\n" +
		"[ -d \"$B\" ] || exit 0\n" +
		"root_ok=1\n" +
		"chmod 700 \"$B\" 2>/dev/null || root_ok=0\n" +
		"seen=0\n" +
		"for d in \"$B\"/*/; do\n" +
		"[ -d \"$d\" ] || continue\n" +
		"seen=1\n" +
		"ok=$root_ok\n" +
		"chmod 700 \"$d\" 2>/dev/null || ok=0\n" +
		"for f in \"$d\"/*; do\n" +
		"[ -e \"$f\" ] || continue\n" +
		"chmod go-rwx \"$f\" 2>/dev/null || ok=0\n" +
		"done\n" +
		"if [ \"$ok\" = 1 ]; then printf 'AM_TIGHTENED\\n'; else printf 'AM_TIGHTEN_FAILED\\n'; fi\n" +
		"done\n" +
		"[ \"$root_ok\" = 1 ] || [ \"$seen\" = 1 ] || printf 'AM_TIGHTEN_FAILED\\n'\n" +
		"exit 0\n"
}

func (s *Set) tighten(ctx context.Context, host string) (Tightened, error) {
	if host == hosts.LocalHost || !s.d.Hosts.Connected(host) {
		return Tightened{}, nil
	}
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil {
		return Tightened{}, err
	}
	if fence == nil {
		return Tightened{}, nil
	}
	res, err := s.d.Exec.Exec(ctx, *fence, TightenScript(hosts.RemoteRootFor(s.d.Instance, s.d.Instance != "")), nil)
	if err != nil {
		return Tightened{}, err
	}
	if res.ExitCode != 0 {
		return Tightened{}, fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return Count(res.Stdout), nil
}

func (s *Set) Tighten(ctx context.Context, host string) {
	r, err := s.tighten(ctx, host)
	s.owedMu.Lock()
	defer s.owedMu.Unlock()
	switch {
	case err != nil:
		s.owed[host] = struct{}{}
		slog.Warn("could not tighten remote bot directories; will retry", "host", host, "error", err)
	case r.Failed > 0:
		s.owed[host] = struct{}{}
		slog.Warn("some remote bot directories could not be tightened; will retry", "host", host, "tightened", r.Tightened, "failed", r.Failed)
	default:
		delete(s.owed, host)
		if r.Tightened > 0 {
			slog.Info("tightened remote bot directories", "host", host, "bots", r.Tightened)
		}
	}
}

func (s *Set) Owed() []string {
	s.owedMu.Lock()
	defer s.owedMu.Unlock()
	out := make([]string, 0, len(s.owed))
	for h := range s.owed {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

func (s *Set) TightenSoon(host string) { s.tightens.push(host) }

func (s *Set) runPerms(ctx context.Context) {
	defer s.tightens.stop()
	retry := time.NewTimer(or(s.d.PermsEvery, PermsEvery))
	defer retry.Stop()
	for {
		for _, host := range s.tightens.take() {
			s.tightens.start(ctx, host, s.Tighten)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.tightens.wake:
		case <-retry.C:
			s.retryOwed(ctx)
			retry.Reset(or(s.d.PermsEvery, PermsEvery))
		}
	}
}

func (s *Set) retryOwed(ctx context.Context) {
	for _, host := range s.Owed() {
		s.Tighten(ctx, host)
	}
}
