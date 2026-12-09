package health

import (
	"context"
	"log/slog"
	"sort"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

var blindProbes = struct {
	mu sync.Mutex
	m  map[string][]string
}{m: map[string][]string{}}

func NoteBlind(dataDir string, failed []string) {
	list := append([]string(nil), failed...)
	sort.Strings(list)
	list = dedupSorted(list)
	blindProbes.mu.Lock()
	defer blindProbes.mu.Unlock()
	blindProbes.m[dataDir] = list
}

func BlindNow(dataDir string) []string {
	blindProbes.mu.Lock()
	defer blindProbes.mu.Unlock()
	return append([]string(nil), blindProbes.m[dataDir]...)
}

func dedupSorted(in []string) []string {
	out := in[:0]
	for i, s := range in {
		if i == 0 || s != in[i-1] {
			out = append(out, s)
		}
	}
	return out
}

func SystemHealth(ctx context.Context, s *db.CoreStore, dataDir string) map[string]any {
	open, err := OpenIncidents(ctx, s)
	if err != nil {
		slog.Warn("could not read open incidents", "error", err)
		return map[string]any{
			"status":         "unknown",
			"error":          "could not read the incident table",
			"open_incidents": nil,
			"incidents":      []any{},
		}
	}
	severity := "healthy"
	incidents := make([]any, 0, len(open))
	for _, i := range open {
		severity = Worst(severity, i.Severity)
		incidents = append(incidents, i.ToJSON())
	}
	blind := BlindNow(dataDir)
	if len(blind) > 0 {
		severity = Worst(severity, "unknown")
	}
	return map[string]any{
		"status":         severity,
		"open_incidents": len(open),
		"incidents":      incidents,
		"blind_probes":   blind,
	}
}
