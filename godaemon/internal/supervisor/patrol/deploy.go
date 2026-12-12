package patrol

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	lastDeployFile     = "last-deploy.json"
	lastDeployMaxBytes = 1 << 20
	unknownSHA         = "unknown"
	shortSHALen        = 9
)

type Build struct {
	SHA     string
	SHAFull string
	Dirty   bool
}

func CurrentBuild() Build {
	b := Build{SHA: unknownSHA, SHAFull: unknownSHA, Dirty: true}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return b
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			if s.Value != "" {
				b.SHAFull = s.Value
				b.SHA = s.Value[:min(len(s.Value), shortSHALen)]
			}
		case "vcs.modified":
			b.Dirty = s.Value != "false"
		}
	}
	return b
}

type Deploy struct {
	FS      ports.LocalFS
	DataDir string
	Build   Build

	mu         sync.Mutex
	startedAt  string
	deployedAt string
}

func (d *Deploy) MarkStarted(ctx context.Context) {
	d.StartedAt()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.deployedAt == "" {
		d.deployedAt = d.resolve(ctx, db.Now())
	}
}

func (d *Deploy) StartedAt() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.startedLocked()
}

func (d *Deploy) startedLocked() string {
	if d.startedAt == "" {
		d.startedAt = db.Now()
	}
	return d.startedAt
}

func (d *Deploy) StartedTime() *time.Time {
	ts, ok := rstime.ParseRFC3339(d.StartedAt())
	if !ok {
		return nil
	}
	sec, nanos := ts.Split()
	t := time.Unix(sec, int64(nanos)).UTC()
	return &t
}

func (d *Deploy) JSON() map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	at := d.deployedAt
	if at == "" {
		at = d.startedLocked()
	}
	return map[string]any{"sha": d.Build.SHA, "sha_full": d.Build.SHAFull, "dirty": d.Build.Dirty, "at": at}
}

type deployRecord struct{ sha, at string }

func readRecord(v any) *deployRecord {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	sha, ok := m["sha"].(string)
	if !ok {
		return nil
	}
	at, ok := m["at"].(string)
	if !ok || sha == "" || strings.TrimSpace(at) == "" {
		return nil
	}
	return &deployRecord{sha: sha, at: at}
}

func (d *Deploy) resolve(ctx context.Context, now string) string {
	sha := d.Build.SHA
	if sha == "" || sha == unknownSHA {
		return now
	}
	path := filepath.Join(d.DataDir, lastDeployFile)
	var stored any
	if d.FS != nil {
		if raw, err := d.FS.ReadFile(ctx, path, lastDeployMaxBytes); err == nil {
			if v, err := serdejson.DecodeAny(string(raw)); err == nil {
				stored = v
			}
		}
	}
	current := readRecord(stored)
	if current != nil && current.sha == sha {
		return current.at
	}
	at := now
	if m, ok := stored.(map[string]any); ok {
		if previous := readRecord(m["previous"]); previous != nil && previous.sha == sha {
			at = previous.at
		}
	}
	var previous any
	if current != nil {
		previous = map[string]any{"sha": current.sha, "at": current.at}
	}
	if err := d.write(ctx, path, map[string]any{"sha": sha, "at": at, "previous": previous}); err != nil {
		slog.Warn("could not record this binary's deploy time; it will be recomputed on the next start", "path", path, "error", err)
	}
	return at
}

func (d *Deploy) write(ctx context.Context, path string, body map[string]any) error {
	if d.FS == nil {
		return fmt.Errorf("patrol: local fs is not wired")
	}
	raw, err := serdejson.Marshal(body)
	if err != nil {
		return err
	}
	return d.FS.WriteFileAtomic(ctx, path, raw, 0o644)
}
