package remoteperms

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	RetryEvery  = 300 * time.Second
	execTimeout = 30 * time.Second
)

type Hosts interface {
	Fence(ctx context.Context, host string) (fence ports.HostFence, local, connected, ok bool)
}

type Deps struct {
	Hosts Hosts
	Exec  ports.HostExecPort
	Root  func() string
	Mode  ports.Mode
}

type Tightener struct {
	d     Deps
	every time.Duration
	mu    sync.Mutex
	owed  map[string]bool
}

func New(d Deps) *Tightener { return &Tightener{d: d, every: RetryEvery, owed: map[string]bool{}} }

type Tightened struct {
	Tightened int
	Failed    int
}

func (t *Tightener) Owed() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]string, 0, len(t.owed))
	for h := range t.owed {
		out = append(out, h)
	}
	return out
}

func (t *Tightener) RetryOwed(ctx context.Context) {
	for _, h := range t.Owed() {
		t.RunOnce(ctx, h)
	}
}

func (t *Tightener) Poll(ctx context.Context) {
	tick := time.NewTicker(t.every)
	defer tick.Stop()
	t.pollOn(ctx, tick.C)
}

func (t *Tightener) pollOn(ctx context.Context, tick <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			t.RetryOwed(ctx)
		}
	}
}

func (t *Tightener) RunOnce(ctx context.Context, host string) {
	r, err := t.Tighten(ctx, host)
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case err != nil:
		t.owed[host] = true
		slog.Warn("could not tighten remote bot directories; will retry", "host", host, "error", err)
	case r.Failed > 0:
		t.owed[host] = true
		slog.Warn("some remote bot directories could not be tightened; will retry", "host", host, "tightened", r.Tightened, "failed", r.Failed)
	default:
		delete(t.owed, host)
		if r.Tightened > 0 {
			slog.Info("tightened remote bot directories", "host", host, "bots", r.Tightened)
		}
	}
}

func (t *Tightener) Tighten(ctx context.Context, host string) (Tightened, error) {
	if t.d.Mode != ports.ModeLive {
		return Tightened{}, nil
	}
	fence, local, connected, ok := t.d.Hosts.Fence(ctx, host)
	if !ok || local || !connected {
		return Tightened{}, nil
	}
	ctx = ports.WithExecBudget(ctx, execTimeout)
	res, err := t.d.Exec.Exec(ctx, fence, Script(t.d.Root()), nil)
	if err != nil {
		return Tightened{}, err
	}
	if res.ExitCode != 0 {
		why := res.Stderr
		if why == "" {
			why = "no stderr"
		}
		return Tightened{}, fmt.Errorf("ssh %s failed (exit status: %d): %s", host, res.ExitCode, why)
	}
	return Count(res.Stdout), nil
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

func Script(root string) string {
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
