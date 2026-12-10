package probews

import (
	"context"
	"log/slog"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	Grace    = 30 * time.Second
	FileName = "probe-workspaces.json"
	maxFile  = 4 << 20
)

type Key struct {
	Socket      string
	WorkspaceID string
}

type entry struct {
	Socket      string `json:"socket"`
	WorkspaceID string `json:"workspace_id"`
}

type Registry struct {
	clock    ports.Clock
	files    ports.LocalFS
	mu       sync.Mutex
	running  map[Key]*ports.MonoTime
	unclosed map[Key]struct{}
	dataDir  string
}

func New(clock ports.Clock, files ports.LocalFS) *Registry {
	return &Registry{clock: clock, files: files, running: map[Key]*ports.MonoTime{}, unclosed: map[Key]struct{}{}}
}

func (r *Registry) Init(ctx context.Context, dataDir string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dataDir != "" {
		return
	}
	r.dataDir = dataDir
	for k := range loadFrom(ctx, r.files, filepath.Join(dataDir, FileName)) {
		r.unclosed[k] = struct{}{}
	}
}

func loadFrom(ctx context.Context, files ports.LocalFS, path string) map[Key]struct{} {
	out := map[Key]struct{}{}
	raw, err := files.ReadFile(ctx, path, maxFile)
	if err != nil {
		return out
	}
	var entries []entry
	if err := serdejson.Unmarshal(raw, &entries); err != nil {
		return out
	}
	for _, e := range entries {
		out[Key{e.Socket, e.WorkspaceID}] = struct{}{}
	}
	return out
}

func saveTo(ctx context.Context, files ports.LocalFS, path string, set map[Key]struct{}) {
	entries := make([]entry, 0, len(set))
	for k := range set {
		entries = append(entries, entry{k.Socket, k.WorkspaceID})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Socket != entries[j].Socket {
			return entries[i].Socket < entries[j].Socket
		}
		return entries[i].WorkspaceID < entries[j].WorkspaceID
	})
	data, err := serdejson.Marshal(entries)
	if err != nil {
		data = nil
	}
	if err := files.WriteFileAtomic(ctx, path, data, 0o600); err != nil {
		slog.Warn("could not persist the probe workspace registry; leftovers from this run may be left behind after a restart", "path", path, "error", err)
	}
}

func (r *Registry) persistLocked(ctx context.Context) {
	if r.dataDir != "" {
		saveTo(ctx, r.files, filepath.Join(r.dataDir, FileName), r.unclosed)
	}
}

func (r *Registry) Closed(ctx context.Context, socket, workspaceID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := Key{socket, workspaceID}
	if _, ok := r.unclosed[k]; ok {
		delete(r.unclosed, k)
		r.persistLocked(ctx)
	}
}

func (r *Registry) Leftovers(socket string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []string
	for k := range r.unclosed {
		if until, ok := r.running[k]; k.Socket == socket && !(ok && until == nil) {
			ids = append(ids, k.WorkspaceID)
		}
	}
	sort.Strings(ids)
	return ids
}

func (r *Registry) IsOurs(socket, workspaceID string) bool {
	if r.IsProbe(socket, workspaceID) {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.unclosed[Key{socket, workspaceID}]
	return ok
}

func (r *Registry) Register(ctx context.Context, socket, workspaceID string) (release func()) {
	k := Key{socket, workspaceID}
	r.mu.Lock()
	now := r.clock.MonoNow()
	for key, until := range r.running {
		if until != nil && *until <= now {
			delete(r.running, key)
		}
	}
	r.running[k] = nil
	r.unclosed[k] = struct{}{}
	r.persistLocked(ctx)
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			until := r.clock.MonoNow() + ports.MonoTime(Grace)
			r.running[k] = &until
			r.mu.Unlock()
		})
	}
}

func (r *Registry) IsProbe(socket, workspaceID string) bool {
	return r.isProbeAt(socket, workspaceID, r.clock.MonoNow())
}

func (r *Registry) isProbeAt(socket, workspaceID string, now ports.MonoTime) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.running[Key{socket, workspaceID}]
	switch {
	case !ok:
		return false
	case until == nil:
		return true
	}
	return now < *until
}
