package prompt

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func metaRefusalRig(t *testing.T, cfg ports.MuseAPIConfig, now time.Time) *Orchestrator {
	t.Helper()
	return &Orchestrator{d: OrchestratorDeps{
		Config: portstest.NewFakeConfigReader(ports.ConfigSnapshot{MuseAPI: cfg}),
		Clock:  portstest.NewFakeClock(now.UnixMilli()),
	}}
}

func TestMetaStopRefusalDueMetaBot(t *testing.T) {
	now := time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
	o := metaRefusalRig(t, ports.MuseAPIConfig{Enabled: true, AutoStop: true, StopAt: "2026-12-16T15:59:00+08:00"}, now)
	model := muse.APIModelID
	bot := db.Bot{Kind: muse.Kind, Model: &model}
	r := o.metaStopRefusal(context.Background(), bot)
	if r == nil {
		t.Fatal("due meta bot must be refused")
	}
	reason, _ := r.Body["reason"].(string)
	if !strings.Contains(reason, "免費期已結束") {
		t.Fatalf("reason must say why: %q", reason)
	}
}

func TestMetaStopRefusalPlanBotAndBeforeDeadline(t *testing.T) {
	now := time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
	o := metaRefusalRig(t, ports.MuseAPIConfig{Enabled: true, AutoStop: true, StopAt: "2026-12-16T15:59:00+08:00"}, now)
	plan := "muse-ember-1.1"
	if r := o.metaStopRefusal(context.Background(), db.Bot{Kind: muse.Kind, Model: &plan}); r != nil {
		t.Fatalf("plan bot must not be refused: %+v", r)
	}
	early := metaRefusalRig(t, ports.MuseAPIConfig{Enabled: true, AutoStop: true, StopAt: "2026-12-16T15:59:00+08:00"}, time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC))
	model := muse.APIModelID
	if r := early.metaStopRefusal(context.Background(), db.Bot{Kind: muse.Kind, Model: &model}); r != nil {
		t.Fatalf("before deadline must pass: %+v", r)
	}
	unticked := metaRefusalRig(t, ports.MuseAPIConfig{Enabled: true, AutoStop: false, StopAt: "2026-12-16T15:59:00+08:00"}, now)
	if r := unticked.metaStopRefusal(context.Background(), db.Bot{Kind: muse.Kind, Model: &model}); r != nil {
		t.Fatalf("unticked must pass: %+v", r)
	}
}
