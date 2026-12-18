package supwire

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/rolefaults"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	HealthLoopName  = "supervisor-health"
	healthTick      = 30 * time.Second
	healthCompactIn = time.Hour
)

type HealthLoop struct {
	Store      *db.CoreStore
	Clock      ports.Clock
	Faults     *rolefaults.Table
	Incidents  *IncidentState
	Hosts      func(ctx context.Context) ([]health.HostLink, error)
	Guards     func(ctx context.Context) ([]health.GuardPending, error)
	Reported   func(host string) bool
	Thresholds func() health.Thresholds
	Snapshot   func(ctx context.Context) (map[string]any, error)
	DataDir    string
	Emit       func(kind string, payload map[string]any)
	Every      time.Duration

	once     sync.Once
	detector health.Detector
	debounce *health.Debounce
	previous string
	compact  *ports.MonoTime
}

func (h *HealthLoop) emit(kind string, payload map[string]any) {
	if h.Emit != nil {
		h.Emit(kind, payload)
	}
}

func (h *HealthLoop) Run(ctx context.Context) {
	every := h.Every
	if every <= 0 {
		every = healthTick
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		h.Pass(ctx)
		timer.Reset(every)
	}
}

func (h *HealthLoop) sources(ctx context.Context) health.ObserveSources {
	src := health.ObserveSources{Now: h.Clock.Now(), RoleFault: h.Faults.View}
	src.Hosts = readOrBlind(ctx, h.Hosts, health.KindHostDisconnected, &src.Blind)
	src.GuardPending = readOrBlind(ctx, h.Guards, health.KindRemoteGuardPending, &src.Blind)
	src.GuardReported = h.Reported
	if h.Incidents != nil {
		src.ClassifyFailures = h.Incidents.ClassifyFailureCount()
		src.RemoteShimStale = h.Incidents.RemoteShimStaleSnapshot()
		src.SpoolStuck = map[string]health.SpoolStuck{}
		for host, v := range h.Incidents.SpoolFoldStuckSnapshot() {
			src.SpoolStuck[host] = health.SpoolStuck{Rounds: v.Rounds, Bytes: v.Bytes}
		}
	}
	return src
}

func readOrBlind[T any](ctx context.Context, read func(context.Context) ([]T, error), kind string, blind *[]string) []T {
	if read == nil {
		*blind = append(*blind, kind)
		return nil
	}
	got, err := read(ctx)
	if err != nil {
		slog.Warn("incident probe source unreadable; its open incidents stay as they are this pass", "kind", kind, "error", err)
		*blind = append(*blind, kind)
		return nil
	}
	return got
}

func (h *HealthLoop) Pass(ctx context.Context) {
	h.once.Do(func() { h.debounce = health.NewDebounce(db.NewULID) })
	now := h.Clock.MonoNow()
	if h.compact == nil || h.Clock.Since(*h.compact) >= healthCompactIn {
		h.compact = &now
		switch n, err := store.CompactHandledPayloads(ctx, h.Store, store.CompactHandledAfterSecs, store.CompactHandledMinBytes); {
		case err != nil:
			slog.Warn("could not compact old handled inbox payloads", "error", err)
		case n > 0:
			slog.Info("compacted old handled inbox payloads", "compacted", n)
		}
		switch n, err := store.PruneHandledEvents(ctx, h.Store, store.PruneHandledAfterSecs); {
		case err != nil:
			slog.Warn("could not prune old handled inbox events", "error", err)
		case n > 0:
			slog.Info("pruned old handled log events from the inbox", "pruned", n)
		}
	}
	switch n, err := store.ExpireStalePending(ctx, h.Store, store.ExpirePendingAfterSecs); {
	case err != nil:
		slog.Warn("could not expire stale pending inbox events", "error", err)
	case n > 0:
		slog.Warn("closed pending inbox events nobody picked up within a day", "expired", n)
	}
	h.Faults.Refresh(ctx)
	health.Sweep(ctx, h.Store, h.sources(ctx), h.Thresholds(), &h.detector, h.DataDir, now, h.emit)
	if h.Snapshot == nil {
		return
	}
	snapshot, err := h.Snapshot(ctx)
	if err != nil {
		return
	}
	status := strAt(snapshot, "unknown", "status")
	supStatus := strAt(snapshot, "unknown", "supervisor", "status")
	fingerprint, _ := json.Marshal(map[string]any{
		"status":          status,
		"supervisor":      supStatus,
		"running":         at(snapshot, "bots", "running"),
		"busy":            at(snapshot, "bots", "busy"),
		"pending":         at(snapshot, "pending_assignments"),
		"awaiting_review": at(snapshot, "awaiting_review"),
		"inbox_open":      at(snapshot, "inbox_open"),
		"disconnected":    at(snapshot, "hosts", "disconnected"),
		"incidents":       at(snapshot, "system_health", "open_incidents"),
	})
	if string(fingerprint) != h.previous {
		h.previous = string(fingerprint)
		h.emit("supervisor_health", snapshot)
	}
	severity := health.InboxSeverity(strAt(snapshot, "unknown", "manager_health", "status"), strAt(snapshot, "healthy", "responder_health", "status"))
	if _, err := health.QueueHealthChange(ctx, health.StoreInbox(h.Store), h.debounce, snapshot, severity, supStatus); err != nil {
		slog.Warn("could not queue the supervisor health change; it will be retried", "error", err)
	}
}

func at(m map[string]any, path ...string) any {
	var cur any = m
	for _, k := range path {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = obj[k]
	}
	return cur
}

func strAt(m map[string]any, def string, path ...string) string {
	if s, ok := at(m, path...).(string); ok {
		return s
	}
	return def
}
