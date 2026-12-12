package config

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type hotReadErr struct {
	mtime time.Time
	msg   string
}

type Reader struct {
	path string
	fs   ports.LocalFS

	mu             sync.Mutex
	cfg            Config
	mtime          time.Time
	hasMtime       bool
	hotFingerprint [sha256.Size]byte
	hotReadError   *hotReadErr
}

var _ ports.ConfigReader = (*Reader)(nil)

func OpenReaderFromDataDir(ctx context.Context, dataDir string, lfs ports.LocalFS) (*Reader, error) {
	return OpenReader(ctx, filepath.Join(dataDir, fileName), lfs)
}

func OpenReader(ctx context.Context, path string, lfs ports.LocalFS) (*Reader, error) {
	if lfs == nil {
		return nil, ports.NewPortError(ports.PortInvalidInput, "config reader requires non-nil LocalFS")
	}
	if strings.TrimSpace(path) == "" {
		return nil, ports.NewPortError(ports.PortInvalidInput, "config reader requires non-empty path")
	}
	if err := ctx.Err(); err != nil {
		return nil, &ports.PortError{Kind: ports.PortUnavailable, Message: "open config canceled", Cause: err}
	}
	info, statErr := lfs.Stat(ctx, path)
	if statErr != nil && unresolvableSymlink(ctx, lfs, path) {
		return nil, unresolvableSymlinkError(path)
	}
	if errors.Is(statErr, fs.ErrNotExist) {
		return &Reader{
			path:           path,
			fs:             lfs,
			cfg:            DefaultConfig(),
			hotFingerprint: sha256.Sum256(nil),
		}, nil
	}
	if statErr != nil {
		return nil, fmt.Errorf("stat %s: %w", path, statErr)
	}
	raw, err := lfs.ReadFile(ctx, path, 0)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	cfg, err := parseFile(path, raw)
	if err != nil {
		return nil, err
	}
	return &Reader{
		path:           path,
		fs:             lfs,
		cfg:            cfg,
		mtime:          info.ModTime(),
		hasMtime:       true,
		hotFingerprint: sha256.Sum256(raw),
	}, nil
}

func (r *Reader) PortMode() ports.Mode { return ports.ModeLive }

func (r *Reader) Path() string { return r.path }

func (r *Reader) Snapshot(ctx context.Context) (ports.ConfigSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return ports.ConfigSnapshot{}, &ports.PortError{Kind: ports.PortUnavailable, Message: "config snapshot canceled", Cause: err}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return configToSnapshot(r.cfg), nil
}

func (r *Reader) AgentsFresh(ctx context.Context) (ports.AgentsConfig, error) {
	if err := ctx.Err(); err != nil {
		return ports.AgentsConfig{}, &ports.PortError{Kind: ports.PortUnavailable, Message: "agents_fresh canceled", Cause: err}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refreshHotSectionsLocked(ctx)
	return r.cfg.Agents.ToPort(), nil
}

func (r *Reader) Identity(ctx context.Context, host ports.HostID, name string) (*ports.IdentityInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, &ports.PortError{Kind: ports.PortUnavailable, Message: "config identity canceled", Cause: err}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var fallback *ports.IdentityInfo
	for _, id := range r.cfg.Identities {
		if id.Name != name {
			continue
		}
		if strings.TrimSpace(id.Host) == string(host) {
			info := identityToPort(id)
			return &info, nil
		}
		if id.IsHostless() && fallback == nil {
			info := identityToPort(id)
			fallback = &info
		}
	}
	return fallback, nil
}

func (r *Reader) Host(ctx context.Context, name ports.HostID) (*ports.HostCfgInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, &ports.PortError{Kind: ports.PortUnavailable, Message: "config host canceled", Cause: err}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, h := range r.cfg.Hosts {
		if h.Name == string(name) {
			info := hostToPort(h)
			return &info, nil
		}
	}
	return nil, nil
}

func (r *Reader) refreshHotSectionsLocked(ctx context.Context) {
	info, err := r.fs.Stat(ctx, r.path)
	if err != nil {
		return
	}
	mtime := info.ModTime()
	raw, err := r.fs.ReadFile(ctx, r.path, 0)
	if err != nil {
		msg := err.Error()
		if r.hotReadError == nil || !r.hotReadError.mtime.Equal(mtime) || r.hotReadError.msg != msg {
			slog.Warn("config.toml changed on disk but could not be read; keeping in-memory [agents]", "path", r.path, "error", msg)
		}
		r.hotReadError = &hotReadErr{mtime: mtime, msg: msg}
		return
	}
	r.hotReadError = nil
	fp := sha256.Sum256(raw)
	if fp == r.hotFingerprint {
		r.mtime = mtime
		r.hasMtime = true
		return
	}
	r.hotFingerprint = fp
	r.mtime = mtime
	r.hasMtime = true
	if strings.TrimSpace(string(raw)) == "" {
		slog.Warn("config.toml changed on disk but is blank; keeping in-memory [agents]", "path", r.path)
		return
	}
	parsed, err := Parse(raw)
	if err != nil {
		slog.Warn("config.toml changed on disk but failed to parse; keeping in-memory [agents]", "path", r.path, "error", err)
		return
	}
	WarnHostBaselineOnce(parsed)
	r.cfg.Agents = parsed.Agents
	r.cfg.Updates = parsed.Updates
	r.cfg.Quota = parsed.Quota
}

func configToSnapshot(cfg Config) ports.ConfigSnapshot {
	agents := cfg.Agents.ToPort()
	snap := ports.ConfigSnapshot{
		Listen:               cfg.Server.Listen,
		ExternalAccess:       cfg.Server.ExternalAccess != nil && *cfg.Server.ExternalAccess,
		TimeZone:             agents.TimeZone(),
		AutoUpdate:           len(cfg.Updates.Auto) > 0,
		ExcludeDynamicPrompt: cfg.Claude.ExcludeDynamicSystemPrompt,
		FleetOperators:       append([]string(nil), agents.FleetOperators...),
		Agents:               agents,
		Codex: ports.CodexConfig{
			InstantInterrupt: cfg.Codex.InstantInterrupt,
			StopHook:         cfg.Codex.StopHook,
		},
		Judge:     cfg.Judge.ToPort(),
		ClaudeAPI: cfg.ClaudeAPI.ToPort(),
	}
	if len(cfg.Identities) > 0 {
		snap.Identities = make([]ports.IdentityInfo, len(cfg.Identities))
		for i, id := range cfg.Identities {
			snap.Identities[i] = identityToPort(id)
		}
	}
	if len(cfg.Hosts) > 0 {
		snap.Hosts = make([]ports.HostCfgInfo, len(cfg.Hosts))
		for i, h := range cfg.Hosts {
			snap.Hosts[i] = hostToPort(h)
		}
	}
	return snap
}

func identityToPort(id IdentityCfg) ports.IdentityInfo {
	info := ports.IdentityInfo{
		Name: id.Name,
		Host: ports.HostID(strings.TrimSpace(id.Host)),
		Kind: id.Kind,
	}
	if len(id.Env) > 0 {
		info.Env = make(map[string]string, len(id.Env))
		for k, v := range id.Env {
			info.Env[k] = v
		}
	}
	return info
}

func hostToPort(h HostCfg) ports.HostCfgInfo {
	return ports.HostCfgInfo{
		Name:          h.Name,
		SSH:           h.SSH,
		SharedSession: h.SharedSession,
	}
}
