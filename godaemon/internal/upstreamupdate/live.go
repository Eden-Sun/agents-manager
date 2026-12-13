package upstreamupdate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const sqlRunningCount = "SELECT COUNT(*) FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id " +
	"WHERE b.kind = ? AND p.host = ? AND r.state IN ('starting','running','stopping')"

func InUseFrom(ht *tools.HostTools, kind string, running int64) bool {
	if ht == nil {
		return true
	}
	defaultOut := false
	if t, ok := ht.Tools[kind]; ok && t.LoggedIn != nil && !*t.LoggedIn {
		defaultOut = true
	}
	identityLive := false
	for _, i := range ht.Identities {
		if i.Kind == kind && (i.LoggedIn == nil || *i.LoggedIn) {
			identityLive = true
		}
	}
	return !(defaultOut && !identityLive && running == 0)
}

func OlderHerdrVersion(cli string, server *string) string {
	if server == nil {
		return cli
	}
	cliV, cok := cliVersionString(cli)
	serverV, sok := cliVersionString(*server)
	if cok && sok && compareVersions(serverV, cliV) < 0 {
		return *server
	}
	return cli
}

type Live struct {
	Store              *db.CoreStore
	Fetch              func(ctx context.Context, url, what string) (string, error)
	CodexChangelog     func(ctx context.Context) (string, error)
	AgyLatest          func(ctx context.Context) (string, error)
	HostNames          func(ctx context.Context) []string
	KindDisabled       func(ctx context.Context, host, kind string) bool
	Tools              func(host string) (tools.HostTools, bool)
	InstalledVersion   func(ctx context.Context, host, kind string) (string, error)
	HerdrServerVersion func(ctx context.Context, host string) (string, bool)
}

func (l Live) missing() bool {
	return l.Store == nil || l.Fetch == nil || l.CodexChangelog == nil || l.AgyLatest == nil || l.HostNames == nil ||
		l.KindDisabled == nil || l.Tools == nil || l.InstalledVersion == nil || l.HerdrServerVersion == nil
}

func upstreamURL(kind string) (string, bool) {
	if kind == "claude" {
		return NpmClaudeLatest, true
	}
	if kind == "herdr" {
		return HerdrReleasesAPI, true
	}
	if kind == "grok" {
		return GrokStableURL, true
	}
	if kind == muse.Kind {
		return muse.ChannelURL, true
	}
	return "", false
}

func (l Live) FetchLatest(ctx context.Context, kind string) (string, error) {
	if kind == "agy" {
		v, err := l.AgyLatest(ctx)
		if err != nil {
			return "", fmt.Errorf("讀不到官方 manifest：%v", err)
		}
		return v, nil
	}
	url, ok := upstreamURL(kind)
	if !ok {
		return "", fmt.Errorf("%s 沒有上游版本來源", kind)
	}
	raw, err := l.Fetch(ctx, url, kind+" 上游版本")
	if err != nil {
		return "", err
	}
	if kind == "claude" {
		return NpmLatest(raw)
	}
	if kind == "grok" {
		return GrokLatest(raw)
	}
	if kind == muse.Kind {
		return muse.Latest(raw)
	}
	return HerdrLatest(raw)
}

func (l Live) Upstream(ctx context.Context, kind string) (string, error) {
	if kind == "codex" {
		md, err := l.CodexChangelog(ctx)
		if err != nil {
			return "", err
		}
		return CodexLatest(md)
	}
	return l.FetchLatest(ctx, kind)
}

func (l Live) Hosts(ctx context.Context, kind string) []string {
	names := l.HostNames(ctx)
	disabled := map[string]bool{}
	if kind != "herdr" {
		for _, name := range names {
			if l.KindDisabled(ctx, name, kind) {
				disabled[name] = true
			}
		}
	}
	out := []string{}
	for _, name := range names {
		if disabled[name] {
			continue
		}
		ht, ok := l.Tools(name)
		if !ok {
			continue
		}
		installed := ht.HerdrCLI != nil
		if kind != "herdr" {
			installed = ht.Tools[kind].Installed
		}
		if installed {
			out = append(out, name)
		}
	}
	return out
}

func (l Live) Installed(ctx context.Context, host, kind string) (string, error) {
	if kind != "herdr" {
		return l.InstalledVersion(ctx, host, kind)
	}
	ht, ok := l.Tools(host)
	if !ok || ht.HerdrCLI == nil {
		return "", errors.New("讀不到 `herdr --version`")
	}
	if server, ok := l.HerdrServerVersion(ctx, host); ok {
		return OlderHerdrVersion(*ht.HerdrCLI, &server), nil
	}
	return *ht.HerdrCLI, nil
}

func (l Live) Running(ctx context.Context, host, kind string) (int64, error) {
	var running int64
	err := l.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlRunningCount, kind, host)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&running)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return running, err
}

func (l Live) InUse(ctx context.Context, host, kind string) bool {
	if kind == "herdr" {
		return true
	}
	running, err := l.Running(ctx, host, kind)
	if err != nil {
		slog.Warn("upstream_update: 查不到 run，當作在用", "host", host, "kind", kind, "error", err)
		return true
	}
	if ht, ok := l.Tools(host); ok {
		return InUseFrom(&ht, kind, running)
	}
	return InUseFrom(nil, kind, running)
}

type CachedLive struct {
	Live  Live
	Watch *Watch
}

func (c CachedLive) Upstream(_ context.Context, kind string) (string, error) {
	c.Watch.mu.Lock()
	cached, ok := c.Watch.upstream[kind]
	c.Watch.mu.Unlock()
	if ok {
		return cached.version, nil
	}
	if s, ok := c.Watch.status(kind); ok && s.LatestVersion != nil {
		return *s.LatestVersion, nil
	}
	return "", fmt.Errorf("%s 尚未快取上游版本", kind)
}

func (c CachedLive) Hosts(ctx context.Context, kind string) []string { return c.Live.Hosts(ctx, kind) }

func (c CachedLive) Installed(ctx context.Context, host, kind string) (string, error) {
	return c.Live.Installed(ctx, host, kind)
}

func (c CachedLive) InUse(ctx context.Context, host, kind string) bool {
	return c.Live.InUse(ctx, host, kind)
}

func (w *Watch) RememberUpstream(kind, version string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.upstream == nil {
		w.upstream = map[string]cachedUpstream{}
	}
	w.upstream[kind] = cachedUpstream{at: w.mono(), version: version, ts: w.now()}
}
