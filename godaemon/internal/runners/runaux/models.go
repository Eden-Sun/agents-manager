package runaux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	localRPCTimeout   = 20 * time.Second
	remoteRPCHoldSecs = 6
	agyModelsTimeout  = 30 * time.Second
	grokModelsTimeout = 30 * time.Second
	localProbeTimeout = 10 * time.Second
	codexRPCID        = 2
)

type ModelsDeps struct {
	MuseAPI func(ctx context.Context) muse.APIConfig
	Cache   *ModelsCache
	Files   ports.LocalFS
	Exec    ports.HostExecPort
	Spawn   ports.StdioSpawner
	Hosts   HostTable
	Tools   ToolLookup
	Prefs   KindPrefs
	Pane    AgyPanePort
	DataDir string
}

type Models struct {
	ModelsDeps
}

func NewModels(d ModelsDeps) *Models {
	return &Models{ModelsDeps: d}
}

func (m *Models) execRaw(ctx context.Context, host, script string, timeout time.Duration) (ports.ExecResult, error) {
	fence, ok := m.Hosts.Fence(ctx, host)
	if !ok {
		return ports.ExecResult{}, fmt.Errorf("unknown host `%s`", host)
	}
	if host != localHost {
		path, ok := m.Hosts.RemotePath(ctx, fence)
		if !ok {
			return ports.ExecResult{}, fmt.Errorf("host `%s` changed generation; refusing to run", host)
		}
		script = hosts.RemotePathPrefix(path) + script
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return m.Exec.Exec(ctx, fence, script, nil)
}

func (m *Models) execOK(ctx context.Context, host, script string, timeout time.Duration) (string, error) {
	res, err := m.execRaw(ctx, host, script, timeout)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("exit %d on %s: %s", res.ExitCode, host, strings.TrimSpace(res.Stderr))
	}
	return res.Stdout, nil
}

func (m *Models) resolveLocalExe(ctx context.Context, exe string, probeTimeout time.Duration) (string, error) {
	if strings.Contains(exe, "/") {
		return exe, nil
	}
	probe := tools.LoginAbsSh(exe) + `; printf '%s\n' "$p"`
	out, err := m.execOK(ctx, localHost, probe, probeTimeout)
	if err != nil {
		return "", err
	}
	p := strings.TrimSpace(out)
	if p == "" {
		return "", fmt.Errorf("`%s` is not installed on this machine", exe)
	}
	return p, nil
}

func (m *Models) codexRPCLocal(ctx context.Context, exe string, lines []string, home *string) (any, error) {
	exe, err := m.resolveLocalExe(ctx, exe, localProbeTimeout)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	if home != nil {
		env["CODEX_HOME"] = *home
	}
	proc, err := m.Spawn.Spawn(ctx, ports.StdioSpec{Program: exe, Args: []string{"app-server"}, Env: env})
	if err != nil {
		return nil, fmt.Errorf("spawn %s app-server: %w", exe, err)
	}
	defer proc.Close()
	for _, line := range lines {
		if err := proc.WriteLine(ctx, []byte(line)); err != nil {
			return nil, err
		}
	}
	for {
		line, err := proc.ReadLine(ctx)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, errors.New("codex app-server exited before answering")
			}
			return nil, err
		}
		if resp, found, err := FindResponse(string(line), codexRPCID); found {
			return resp, err
		}
	}
}

func (m *Models) codexRPCIn(ctx context.Context, host string, home *string, method string, params any) (any, error) {
	lines, err := RPCLines(codexRPCID, method, params)
	if err != nil {
		return nil, err
	}
	exe, ok := m.Tools.CachedPath(ctx, host, "codex")
	if !ok {
		exe = "codex"
	}
	if host == localHost {
		limited, cancel := context.WithTimeout(ctx, localRPCTimeout)
		defer cancel()
		resp, err := m.codexRPCLocal(limited, exe, lines, home)
		if err != nil && ctx.Err() == nil && errors.Is(limited.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("codex app-server `%s` timed out", method)
		}
		return resp, err
	}
	quoted := make([]string, 0, len(lines))
	for _, l := range lines {
		quoted = append(quoted, hosts.SHQuote(l))
	}
	env := ""
	if home != nil {
		env = HomeEnvPrefix("CODEX_HOME", *home)
	}
	script := env + "{ printf '%s\\n' " + strings.Join(quoted, " ") + fmt.Sprintf("; sleep %d; } | ", remoteRPCHoldSecs) +
		hosts.SHQuote(exe) + ` app-server 2>/dev/null | awk '{print} /"id":` + fmt.Sprint(codexRPCID) + `[,}]/ {exit}'` + "\n"
	out, err := m.execOK(ctx, host, script, 0)
	if err != nil {
		return nil, fmt.Errorf("codex app-server on %s: %w", host, err)
	}
	resp, found, err := FindResponse(out, codexRPCID)
	if !found {
		return nil, fmt.Errorf("codex app-server on %s: no response to `%s`:\n%s", host, method, strings.TrimSpace(out))
	}
	return resp, err
}

func (m *Models) readOptional(ctx context.Context, host, pathExpr string) (string, error) {
	var timeout time.Duration
	if host == localHost {
		timeout = localProbeTimeout
	}
	out, err := m.execOK(ctx, host, OptionalCatScript(pathExpr)+"\n", timeout)
	if err != nil {
		return "", fmt.Errorf("read %s on %s: %w", pathExpr, host, err)
	}
	return out, nil
}

func (m *Models) identityHome(ctx context.Context, host string, identity *string, kind, varName string) (*string, error) {
	if identity == nil {
		return nil, nil
	}
	idn, ok := m.Tools.Identity(ctx, host, *identity)
	if !ok || idn.Kind != kind {
		return nil, nil
	}
	dir, ok := idn.Env[varName]
	if !ok {
		return nil, nil
	}
	home, err := m.Tools.HostHome(ctx, host)
	if err != nil {
		return nil, err
	}
	expanded := config.ExpandHome(dir, home)
	return &expanded, nil
}

func (m *Models) agyModelList(ctx context.Context, host string, identity *string) (string, []Model, error) {
	exe, ok := m.Tools.CachedPath(ctx, host, "agy")
	if !ok {
		return "static", AgyStaticModels(), nil
	}
	home, err := m.identityHome(ctx, host, identity, "agy", "HOME")
	if err != nil {
		return "", nil, err
	}
	if host == localHost {
		res, err := m.execRaw(ctx, host, AgyModelsScript(exe, home), agyModelsTimeout)
		if err == nil {
			if models := AgyModelsFromText(res.Stdout); len(models) > 0 {
				return "agy-cli", models, nil
			}
		}
		return "static", AgyStaticModels(), nil
	}
	script := "( " + AgyModelsScript(exe, home) + " ) 2>/dev/null || true\n"
	if res, err := m.execRaw(ctx, host, script, agyModelsTimeout); err == nil {
		if models := AgyModelsFromText(res.Stdout); len(models) > 0 {
			return "agy-cli", models, nil
		}
	}
	if m.Pane == nil {
		return "static", AgyStaticModels(), nil
	}
	models, err := m.Pane.AgyModelsOnPane(ctx, host, exe, home)
	if err != nil {
		name := ""
		if identity != nil {
			name = *identity
		}
		slog.Debug("agy models pane probe failed; falling back to the last known list", "host", host, "identity", name, "error", err.Error())
		return "static", AgyStaticModels(), nil
	}
	if len(models) == 0 {
		return "static", AgyStaticModels(), nil
	}
	return "agy-cli", models, nil
}

func (m *Models) fetch(ctx context.Context, host, kind string, identity *string) (map[string]any, error) {
	if m.Prefs.KindDisabled(ctx, host, kind) {
		return nil, fmt.Errorf("kind `%s` is disabled on host `%s`", kind, host)
	}
	if kind == "grok" && identity == nil && m.Prefs.IdentityDisabled(ctx, host, "grok", defaultAccount) {
		return nil, fmt.Errorf("kind `grok` default account is disabled on host `%s`", host)
	}
	var source string
	var models []Model
	switch kind {
	case "codex":
		home, err := m.identityHome(ctx, host, identity, "codex", "CODEX_HOME")
		if err != nil {
			return nil, err
		}
		r, err := m.codexRPCIn(ctx, host, home, "model/list", map[string]any{"includeHidden": false})
		if err != nil {
			return nil, err
		}
		list := CodexModelsFromRPC(r)
		if len(list) == 0 {
			return nil, errors.New("codex app-server returned no models")
		}
		cfg, err := m.readOptional(ctx, host, HomeFileExpr(home, ".codex", "config.toml"))
		if err != nil {
			return nil, err
		}
		source, models = "codex-app-server", CodexApplyIdentityConfig(list, cfg)
	case "grok":
		home, err := m.identityHome(ctx, host, identity, "grok", "GROK_HOME")
		if err != nil {
			return nil, err
		}
		env := ""
		if home != nil {
			env = HomeEnvPrefix("GROK_HOME", *home)
		}
		exe, ok := m.Tools.CachedPath(ctx, host, "grok")
		if !ok {
			exe = "grok"
		}
		var text string
		if host == localHost {
			script := env + `( "${SHELL:-/bin/sh}" -lic ` + hosts.SHQuote(exe+" models") + ` 2>/dev/null || ` + hosts.SHQuote(exe) + ` models 2>/dev/null )`
			res, execErr := m.execRaw(ctx, host, script, grokModelsTimeout)
			if execErr != nil {
				return nil, execErr
			}
			text = res.Stdout
		} else {
			text, err = m.execOK(ctx, host, env+hosts.SHQuote(exe)+" models 2>/dev/null </dev/null\n", 0)
		}
		if err != nil {
			return nil, err
		}
		list := GrokModelsFromText(text)
		if len(list) == 0 {
			return nil, fmt.Errorf("could not parse `grok models` output:\n%s", strings.TrimSpace(text))
		}
		cfg, err := m.readOptional(ctx, host, HomeFileExpr(home, ".grok", "config.toml"))
		if err != nil {
			return nil, err
		}
		cache, err := m.readOptional(ctx, host, HomeFileExpr(home, ".grok", "models_cache.json"))
		if err != nil {
			return nil, err
		}
		source, models = "grok-cli", EnrichGrokModels(list, cache, cfg)
	case "claude":
		dir, err := m.identityHome(ctx, host, identity, "claude", "CLAUDE_CONFIG_DIR")
		if err != nil {
			return nil, err
		}
		text, err := m.readOptional(ctx, host, HomeFileExpr(dir, ".claude", "settings.json"))
		if err != nil {
			return nil, err
		}
		global, perModel := ParseClaudeEffortSettings(text)
		source, models = "static", ClaudeStaticModels(global, perModel, ParseClaudeDefaultModel(text))
	case kinds.MuseClaude:
		source, models = "static", []Model{}
		if host == localHost && m.MuseAPI != nil {
			cfg := m.MuseAPI(ctx)
			if cfg.Enabled && museAPIKeyReady(cfg.KeyFile) {
				models = ClaudeMetaAPIModels()
			}
		}
	case "agy":
		src, list, err := m.agyModelList(ctx, host, identity)
		if err != nil {
			return nil, err
		}
		source, models = src, list
	case muse.Kind:
		list, err := m.museModelList(ctx, host, identity)
		if err != nil {
			return nil, err
		}
		source, models = "muse-cli", list
	default:
		return nil, fmt.Errorf("unknown kind `%s`", kind)
	}
	return map[string]any{
		"kind":       kind,
		"host":       host,
		"source":     source,
		"fetched_at": db.Now(),
		"models":     models,
	}, nil
}

func filterIdentity(kind string, identity *string) *string {
	if identity != nil && tools.IsBuiltinDefaultIdentity(kind, *identity) {
		return nil
	}
	return identity
}

func (m *Models) List(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error) {
	identity = filterIdentity(kind, identity)
	key := CacheKey(host, kind, identity)
	if !refresh {
		if v, ok := m.Cache.Get(key); ok {
			return v, nil
		}
	}
	fence, ok := m.Hosts.Fence(ctx, host)
	if !ok {
		return nil, fmt.Errorf("unknown host `%s`", host)
	}
	fetched, err := m.fetch(ctx, host, kind, identity)
	var v map[string]any
	switch {
	case err == nil && fetched["source"] != "static":
		m.saveLastKnown(ctx, host, kind, identity, fetched)
		v = fetched
	case err == nil && (kind == "claude" || kind == kinds.MuseClaude):
		v = fetched
	case err == nil:
		if last, ok := m.fallbackLastKnown(ctx, host, kind, identity); ok {
			return last, nil
		}
		v = fetched
	default:
		if last, ok := m.fallbackLastKnown(ctx, host, kind, identity); ok {
			return last, nil
		}
		return nil, err
	}
	if !m.Hosts.IsCurrent(ctx, fence) {
		return nil, fmt.Errorf("host `%s` was reconnected/reconfigured while listing %s models; stale result discarded", host, kind)
	}
	m.Cache.Evict()
	m.Cache.Put(key, v)
	return v, nil
}
