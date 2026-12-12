package tools

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Cache struct {
	mu    sync.Mutex
	hosts map[string]*HostTools
}

func NewCache() *Cache {
	return &Cache{hosts: make(map[string]*HostTools)}
}

func (c *Cache) snapshot(host string) (HostTools, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ht, ok := c.hosts[host]
	if !ok {
		return HostTools{}, false
	}
	out := *ht
	out.Identities = make(map[string]IdentityInfo, len(ht.Identities))
	for k, v := range ht.Identities {
		out.Identities[k] = v
	}
	out.Tools = make(map[string]ToolInfo, len(ht.Tools))
	for k, v := range ht.Tools {
		out.Tools[k] = v
	}
	out.ShellIdentities = append([]Identity(nil), ht.ShellIdentities...)
	return out, true
}

func (c *Cache) Snapshot(host string) (HostTools, bool) {
	return c.snapshot(host)
}

func (c *Cache) Publish(ctx context.Context, auth ports.HostAuthority, host string, ht HostTools, fence ports.HostFence) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !authCurrent(ctx, auth, fence) || !authClaim(ctx, auth, fence) {
		return false
	}
	c.hosts[host] = &ht
	return true
}

func (c *Cache) Update(ctx context.Context, auth ports.HostAuthority, host string, fence ports.HostFence, fn func(ht *HostTools) bool) bool {
	return c.write(ctx, auth, host, fence, fn)
}

func (c *Cache) write(ctx context.Context, auth ports.HostAuthority, host string, fence ports.HostFence, fn func(ht *HostTools) bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !authCurrent(ctx, auth, fence) {
		return false
	}
	ht, ok := c.hosts[host]
	if !ok {
		return false
	}
	return fn(ht)
}

func execText(ctx context.Context, exec ports.HostExecPort, fence ports.HostFence, cmd string, budget time.Duration) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	res, err := exec.Exec(cctx, fence, cmd, nil)
	if err != nil {
		return "", err
	}
	return res.Stdout, nil
}

type Detection struct {
	Tools    HostTools
	ProbeOut string
}

func Detect(ctx context.Context, d Deps, host string, fence ports.HostFence) (Detection, error) {
	if fence.HostID != host {
		return Detection{}, fmt.Errorf("host fence for `%s` cannot detect `%s`", fence.HostID, host)
	}
	out, err := execText(ctx, d.Exec, fence, ProbeSh, ProbeTimeout)
	if err != nil {
		return Detection{}, err
	}
	tools := ParseProbe(out)
	shell := ParseShellIdentities(out)
	ht := HostTools{
		Tools:           tools,
		Identities:      detectIdentities(ctx, d, host, fence, tools, shell),
		ShellIdentities: shell,
		UTCOffsetSecs:   ParseUTCOffset(out),
		HerdrCLI:        ParseHerdrCLI(out),
		CheckedAt:       d.Now(),
	}
	if !d.Cache.Publish(ctx, d.Auth, host, ht, fence) {
		return Detection{}, SupersededError{Host: host}
	}
	return Detection{Tools: ht, ProbeOut: out}, nil
}

func detectIdentities(ctx context.Context, d Deps, host string, fence ports.HostFence, tools map[string]ToolInfo, shell []Identity) map[string]IdentityInfo {
	all := MergeIdentities(d.Config(ctx), host, shell, true)
	if len(all) == 0 {
		return map[string]IdentityInfo{}
	}
	cached, _ := d.Cache.snapshot(host)
	known := cached.Identities
	home, err := d.Auth.Home(ctx, fence)
	if err != nil {
		reason := fmt.Sprintf("host HOME 讀取失敗：%s", err)
		slog.Warn("identity detection skipped because the host HOME is unreadable", "host", host, "error", err)
		out := make(map[string]IdentityInfo, len(all))
		for _, m := range all {
			info := UnknownIdentity(m.Identity.Name, m.Identity.Kind, m.Source, nil)
			CarryOver(&info, prevIdentity(known, m.Identity.Name))
			info.Reason = strPtr(reason)
			out[m.Identity.Name] = info
		}
		return out
	}
	if !authCurrent(ctx, d.Auth, fence) {
		return map[string]IdentityInfo{}
	}
	dirOf := func(i Identity) *string {
		v, ok := i.Env["CLAUDE_CONFIG_DIR"]
		if !ok {
			return nil
		}
		s := config.ExpandHome(v, home)
		return &s
	}
	out := make(map[string]IdentityInfo, len(all))
	for _, m := range all {
		i := m.Identity
		info := UnknownIdentity(i.Name, i.Kind, m.Source, dirOf(i))
		switch {
		case tools[i.Kind].Path != nil && LoginProbeArgs(i.Kind, host) != nil:
			info.Reason = strPtr("auth status 尚未取得結果")
		case tools[i.Kind].Path != nil && i.Kind == claudeKind:
			info.Reason = strPtr("遠端 claude 的登入狀態要等 pane 探測")
		case tools[i.Kind].Path != nil:
			info.Reason = strPtr("這個 kind 沒有可用的 auth status 探測")
		default:
			info.Reason = strPtr(i.Kind + " CLI 不在 PATH")
		}
		out[i.Name] = info
	}
	var items []IdentityProbe
	for _, m := range all {
		i := m.Identity
		args := LoginProbeArgs(i.Kind, host)
		if args == nil {
			continue
		}
		bin := tools[i.Kind].Path
		if bin == nil {
			continue
		}
		env := make(map[string]string)
		for k, v := range i.Env {
			if ValidEnvName(k) {
				env[k] = config.ExpandHome(v, home)
			}
		}
		items = append(items, IdentityProbe{Name: i.Name, Kind: i.Kind, Bin: *bin, Env: env, Args: args})
	}
	if len(items) == 0 {
		return out
	}
	kinds := make(map[string]string, len(items))
	for _, it := range items {
		kinds[it.Name] = it.Kind
	}
	script := IdentityProbeSh(items)
	probed, err := execText(ctx, d.Exec, fence, script, IdentityProbeTimeout)
	if err == nil {
		for name, info := range ParseIdentityProbe(probed, kinds, d.Now()) {
			if prev, ok := out[name]; ok {
				info.Source = prev.Source
				info.ConfigDir = prev.ConfigDir
			}
			CarryOver(&info, prevIdentity(known, name))
			out[name] = info
		}
	} else {
		reason := fmt.Sprintf("auth status 探測失敗：%s", err)
		for name, info := range out {
			info.Reason = strPtr(reason)
			out[name] = info
		}
		slog.Warn("identity login detection failed", "host", host, "error", err)
	}
	for name, info := range out {
		CarryOver(&info, prevIdentity(known, name))
		out[name] = info
	}
	return out
}

func prevIdentity(known map[string]IdentityInfo, name string) *IdentityInfo {
	if v, ok := known[name]; ok {
		return &v
	}
	return nil
}

func ProbeHerdrCLI(ctx context.Context, exec ports.HostExecPort, fence ports.HostFence) *string {
	out, err := execText(ctx, exec, fence, HerdrCLISh, ProbeTimeout)
	if err != nil {
		return nil
	}
	return ParseHerdrCLI(out)
}

func PollAliases(ctx context.Context, exec ports.HostExecPort, fence ports.HostFence) ([]Identity, bool) {
	out, err := execText(ctx, exec, fence, AliasSh, ProbeTimeout)
	if err != nil {
		slog.Debug("alias poll failed", "host", fence.HostID, "error", err)
		return nil, false
	}
	return ParseShellIdentities(out), true
}

func EnsureAgyShadowHome(ctx context.Context, exec ports.HostExecPort, fence ports.HostFence, env map[string]string, realHome string) error {
	raw, ok := AgyIdentityHome(env)
	if !ok {
		return nil
	}
	dir := config.ExpandHome(raw, realHome)
	if dir == realHome {
		return nil
	}
	_, err := execText(ctx, exec, fence, AgyShadowHomeSh(dir, realHome), AgyShadowTimeout)
	return err
}

func (d Deps) identityForHostCached(ctx context.Context, host, name string) (Identity, bool) {
	cached, known := d.Cache.snapshot(host)
	list := IdentitiesForHost(d.Config(ctx), host, cached.ShellIdentities, known)
	return IdentityForHost(list, name)
}

type RecheckOutcome struct {
	LoggedIn       *bool
	Changed        bool
	NotifyLoggedIn bool
	ClearPrompt    bool
	Unpark         bool
	UnparkEnv      map[string]string
}

func RecheckIdentityLogin(ctx context.Context, d Deps, host, name string, fence ports.HostFence) RecheckOutcome {
	var out RecheckOutcome
	if !authCurrent(ctx, d.Auth, fence) {
		return out
	}
	idn, ok := d.identityForHostCached(ctx, host, name)
	if !ok || !authCurrent(ctx, d.Auth, fence) {
		return out
	}
	args := ClaudeLoginArgs
	if idn.Kind != claudeKind {
		args = LoginStatusArgs(idn.Kind)
		if args == nil {
			return out
		}
	}
	bin := idn.Kind
	if p := cachedPath(d.Cache, host, idn.Kind); p != "" {
		bin = p
	}
	home, err := d.Auth.Home(ctx, fence)
	if err != nil {
		slog.Warn("skipping identity login recheck because the host HOME is unreadable", "host", host, "identity", name, "error", err)
		return out
	}
	if !authCurrent(ctx, d.Auth, fence) {
		return out
	}
	script := ""
	for _, k := range sortedKeys(idn.Env) {
		if ValidEnvName(k) {
			script += "export " + k + "=" + hosts.SHQuote(config.ExpandHome(idn.Env[k], home)) + "\n"
		}
	}
	quoted := make([]string, 0, len(args))
	for _, a := range args {
		quoted = append(quoted, hosts.SHQuote(a))
	}
	script += muse.VersionEnvPrefix + " " + hosts.SHQuote(bin)
	for _, q := range quoted {
		script += " " + q
	}
	script += " " + LoginProbeStderr(idn.Kind) + " </dev/null"
	answer, err := execText(ctx, d.Exec, fence, script, AgyShadowTimeout)
	if err != nil {
		return out
	}
	loggedIn, account, plan := ReadLoginAnswer(idn.Kind, answer)
	if loggedIn == nil {
		return out
	}
	toCache := LoginAnswerToCache(host == LocalHost, idn.Kind, *loggedIn)
	if toCache == nil {
		return out
	}
	var expires *int64
	if *loggedIn {
		expires = ReadLoginExpiresAt(idn.Kind, answer)
	}
	var login LoginChange
	expiryChanged := false
	now := d.Now()
	d.Cache.write(ctx, d.Auth, host, fence, func(ht *HostTools) bool {
		login = RecordIdentityLogin(ht, name, toCache, account, plan, now)
		expiryChanged = RecordIdentityLoginExpiry(ht, name, true, expires)
		return true
	})
	out.Changed = login.Changed || expiryChanged
	out.ClearPrompt = login.BecameLoggedIn
	if out.Changed {
		out.NotifyLoggedIn = *loggedIn
	}
	if !authCurrent(ctx, d.Auth, fence) {
		return out
	}
	if *loggedIn && idn.Kind == claudeKind {
		out.Unpark = true
		out.UnparkEnv = idn.Env
	}
	out.LoggedIn = loggedIn
	return out
}

func cachedPath(c *Cache, host, kind string) string {
	ht, ok := c.snapshot(host)
	if !ok {
		return ""
	}
	if p := ht.Tools[kind].Path; p != nil {
		return *p
	}
	return ""
}

func (c *Cache) ShellIdentities(host string) ([]Identity, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ht, ok := c.hosts[host]
	if !ok {
		return nil, false
	}
	return slices.Clone(ht.ShellIdentities), true
}

func (c *Cache) HerdrCLI(host string) *string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ht, ok := c.hosts[host]; ok {
		return ht.HerdrCLI
	}
	return nil
}

func (c *Cache) SetHerdrCLI(host string, cli *string, current func() bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !current() {
		return false
	}
	if ht, ok := c.hosts[host]; ok {
		ht.HerdrCLI = cli
	}
	return true
}
