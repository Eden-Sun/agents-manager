package health

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func Sweep(ctx context.Context, s *db.CoreStore, src ObserveSources, t Thresholds, det *Detector, dataDir string, mono ports.MonoTime, emit func(event string, payload map[string]any)) {
	probed := Observe(ctx, s, src, t)
	open, err := OpenIncidents(ctx, s)
	if err != nil {
		slog.Warn("incident sweep skipped: could not read the open incidents", "error", err)
		return
	}
	openKeys := make([]Key, 0, len(open))
	for _, i := range open {
		openKeys = append(openKeys, Key{Kind: i.Kind, Resource: i.Resource})
	}
	if !probed.OK() {
		slog.Warn("some incident probes could not run; their incidents are left as they are", "blind", probed.Failed)
	}
	NoteBlind(dataDir, probed.Failed)
	responderConfigured, err := store.ResponderConfigured(ctx, s)
	if err != nil {
		slog.Warn("incident sweep skipped: could not read whether the responder is configured", "error", err)
		return
	}
	plan := det.Plan(probed.Seen, openKeys, probed.Failed, t, src.Now.Unix(), mono)
	for _, obs := range plan.Open {
		detail := map[string]any{}
		if err := serdejson.UnmarshalString(obs.Detail, &detail); err != nil {
			detail = map[string]any{}
		}
		inc, opened, err := OpenIncident(ctx, s, obs.Kind, obs.Resource, obs.Severity, detail,
			Notifiable(obs.Kind, obs.Resource, responderConfigured))
		if err != nil {
			det.NoteOpenFailed(obs)
			slog.Warn("incident write failed; retrying this notification even if the probe clears", "kind", obs.Kind, "resource", obs.Resource, "error", err)
			continue
		}
		det.AcknowledgeOpen(obs)
		if !opened {
			continue
		}
		slog.Warn("system incident opened", "kind", obs.Kind, "resource", obs.Resource, "severity", obs.Severity)
		emit("supervisor_changed", map[string]any{"incident": inc.ToJSON()})
	}
	for _, k := range plan.Resolve {
		if holdGuardPending(ctx, s, src, k) {
			continue
		}
		inc, err := ResolveIncident(ctx, s, k.Kind, k.Resource, Notifiable(k.Kind, k.Resource, responderConfigured))
		if err != nil || inc == nil {
			continue
		}
		slog.Info("system incident resolved", "kind", k.Kind, "resource", k.Resource)
		emit("supervisor_changed", map[string]any{"incident": inc.ToJSON()})
	}
}
