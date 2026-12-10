package upstreamupdate

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	Sweep       = 600 * time.Second
	upstreamTTL = 3600 * time.Second
	LastFile    = "upstream-update.last.json"
	EventKind   = "upstream_update"
)

type Sources interface {
	Upstream(ctx context.Context, kind string) (string, error)
	Hosts(ctx context.Context, kind string) []string
	Installed(ctx context.Context, host, kind string) (string, error)
	InUse(ctx context.Context, host, kind string) bool
}

type Emitter func(ctx context.Context, kind string, payload map[string]any)

type cachedUpstream struct {
	at      time.Time
	version string
	ts      string
}

type Watch struct {
	mu       sync.Mutex
	upstream map[string]cachedUpstream
	snapshot map[string]Status
	Mono     func() time.Time
	Now      func() string
}

func (w *Watch) mono() time.Time {
	if w.Mono != nil {
		return w.Mono()
	}
	return time.Now()
}

func (w *Watch) now() string {
	if w.Now != nil {
		return w.Now()
	}
	return db.Now()
}

func (w *Watch) Snapshot() []Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []Status
	for _, k := range Kinds {
		if s, ok := w.snapshot[k]; ok {
			out = append(out, s.clone())
		}
	}
	return out
}

func (w *Watch) status(kind string) (Status, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s, ok := w.snapshot[kind]
	return s.clone(), ok
}

func (w *Watch) store(s Status) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.snapshot == nil {
		w.snapshot = map[string]Status{}
	}
	w.snapshot[s.Kind] = s.clone()
}

func (w *Watch) SetSnapshot(s Status) { w.store(s) }

func (w *Watch) ForgetUpstream() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.upstream = nil
}

func (w *Watch) fetchUpstream(ctx context.Context, src Sources, kind string) (Result, string) {
	w.mu.Lock()
	cached, ok := w.upstream[kind]
	w.mu.Unlock()
	if ok && w.mono().Sub(cached.at) < upstreamTTL {
		return Ok(cached.version), cached.ts
	}
	ts := w.now()
	v, err := src.Upstream(ctx, kind)
	if err != nil {
		return Failed(err.Error()), ts
	}
	w.mu.Lock()
	if w.upstream == nil {
		w.upstream = map[string]cachedUpstream{}
	}
	w.upstream[kind] = cachedUpstream{at: w.mono(), version: v, ts: ts}
	w.mu.Unlock()
	return Ok(v), ts
}

func (w *Watch) InstalledClaudeVersion(host string) (string, bool) {
	s, ok := w.status("claude")
	if !ok {
		return "", false
	}
	for _, h := range s.Hosts {
		if h.Host == host {
			if h.InstalledVersion == nil {
				return "", false
			}
			return *h.InstalledVersion, true
		}
	}
	return "", false
}

func (w *Watch) LatestTargetForHost(kind, host string) (string, bool) {
	s, ok := w.status(kind)
	if !ok || !s.HasUpdate || s.TargetVersion == nil {
		return "", false
	}
	for _, h := range s.Hosts {
		if h.Host == host {
			return *s.TargetVersion, true
		}
	}
	return "", false
}

func (w *Watch) BehindTargetForHost(kind, host string) (string, bool) {
	s, ok := w.status(kind)
	if !ok || !s.HasUpdate {
		return "", false
	}
	for _, h := range s.Hosts {
		if h.Host != host || !h.Behind {
			continue
		}
		if s.TargetVersion != nil {
			return *s.TargetVersion, true
		}
		if s.LatestVersion != nil {
			return *s.LatestVersion, true
		}
		return "", false
	}
	return "", false
}

func (w *Watch) NoteInstalled(ctx context.Context, emit Emitter, kind, host, version string) {
	w.mu.Lock()
	s, ok := w.snapshot[kind]
	if !ok {
		w.mu.Unlock()
		return
	}
	s = s.clone()
	at := -1
	for i := range s.Hosts {
		if s.Hosts[i].Host == host {
			at = i
			break
		}
	}
	if at < 0 {
		w.mu.Unlock()
		return
	}
	s.Hosts[at].InstalledVersion = &version
	s.Hosts[at].Error = nil
	s.TargetVersion = s.fleetTarget()
	s.markBehind()
	behind := false
	for _, h := range s.Hosts {
		behind = behind || h.Behind
	}
	s.HasUpdate = behind || s.versionsDiffer(false)
	now := w.now()
	s.CheckedAt = &now
	w.snapshot[kind] = s.clone()
	w.mu.Unlock()
	event := ItemJSON(s)
	event["notify"] = nil
	emit(ctx, EventKind, event)
}

func LastPath(dataDir string) string { return filepath.Join(dataDir, LastFile) }

type LastStore interface {
	Load(ctx context.Context) map[string]string
	Save(ctx context.Context, last map[string]string) error
}

const lastFileCap = 1 << 20

type FileLast struct {
	FS   ports.LocalFS
	Path string
}

func (f FileLast) Load(ctx context.Context) map[string]string {
	out := map[string]string{}
	raw, err := f.FS.ReadFile(ctx, f.Path, lastFileCap)
	if err != nil {
		return out
	}
	var parsed map[string]string
	if json.Unmarshal(raw, &parsed) != nil || parsed == nil {
		return out
	}
	return parsed
}

func (f FileLast) Save(ctx context.Context, last map[string]string) error {
	raw, err := json.MarshalIndent(last, "", "  ")
	if err != nil {
		return err
	}
	return f.FS.WriteFileAtomic(ctx, f.Path, raw, 0o644)
}

func (w *Watch) Tick(ctx context.Context, emit Emitter, src Sources, last LastStore, autoKinds []string) []map[string]any {
	var emitted []map[string]any
	for _, kind := range Kinds {
		upstream, checkedAt := w.fetchUpstream(ctx, src, kind)
		var disks []Disk
		for _, host := range src.Hosts(ctx, kind) {
			line, err := src.Installed(ctx, host, kind)
			if err != nil {
				disks = append(disks, Disk{Host: host, Line: Failed(err.Error())})
			} else {
				disks = append(disks, Disk{Host: host, Line: Ok(line)})
			}
		}
		inUse := map[string]bool{}
		for _, d := range disks {
			inUse[d.Host] = src.InUse(ctx, d.Host, kind)
		}
		status := BuildStatus(kind, upstream, disks, &checkedAt)
		MarkInUse(&status, func(h string) bool {
			v, ok := inUse[h]
			return !ok || v
		})
		isAuto := false
		for _, k := range autoKinds {
			isAuto = isAuto || k == kind
		}
		status.AutoUpdate = isAuto
		notified := last.Load(ctx)
		prev, hadPrev := w.status(kind)
		var notify any
		var lastKind *string
		if v, ok := notified[kind]; ok {
			lastKind = &v
		}
		if AllIdle(status) {
		} else if ShouldNotify(status, lastKind) {
			v := ""
			if status.LatestVersion != nil {
				v = *status.LatestVersion
			}
			notified[kind] = v
			if err := last.Save(ctx, notified); err != nil {
				slog.Warn("upstream_update: 寫不進 last_notified", "kind", kind, "error", err)
			}
			if !isAuto {
				notify = "update"
			}
		} else if status.Error != nil && (!hadPrev || prev.Error == nil) {
			notify = "error"
		}
		if v, ok := notified[kind]; ok {
			status.NotifiedVersion = &v
		}
		if status.Error != nil {
			slog.Warn("upstream_update: 查不到上游最新版", "kind", kind, "error", *status.Error)
		}
		changed := true
		if hadPrev {
			prev.CheckedAt = status.CheckedAt
			changed = !prev.equal(status)
		}
		w.store(status)
		if !changed && notify == nil {
			continue
		}
		ev := ItemJSON(status)
		ev["notify"] = notify
		if notify == "update" {
			slog.Info("上游有新版可裝", "kind", kind, "latest", orUnknown(status.LatestVersion))
		}
		emit(ctx, EventKind, ev)
		emitted = append(emitted, ev)
	}
	return emitted
}
