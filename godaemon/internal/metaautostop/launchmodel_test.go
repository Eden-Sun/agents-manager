package metaautostop

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func revFor(kind, model string) string {
	return launchrev.Of(db.Bot{Kind: kind, Model: &model, ArgsJSON: "[]", EnvJSON: "{}", InjectHooks: 1, AutoApprove: 1})
}

func sqlText(v *string) string {
	if v == nil {
		return "NULL"
	}
	return "'" + strings.ReplaceAll(*v, "'", "''") + "'"
}

type seedRun struct {
	bot, kind, model string
	launchModel      *string
	launchRev        *string
	runtimeModel     string
}

func storeWithRuns(t *testing.T, runs []seedRun) *db.CoreStore {
	t.Helper()
	seed := "INSERT INTO projects(id, path, label, created_at) VALUES ('p', '/tmp/p', 'P', '2026-12-01T00:00:00Z');\n"
	for i, r := range runs {
		seed += fmt.Sprintf("INSERT INTO bots(id, project_id, name, kind, model, hook_token, created_at) VALUES ('%s', 'p', '%s', '%s', '%s', 'tok%d', '2026-12-01T00:00:00Z');\n", r.bot, r.bot, r.kind, r.model, i)
		seed += fmt.Sprintf("INSERT INTO runs(id, bot_id, state, started_at, runtime_model, launch_model, launch_rev) VALUES ('run-%s', '%s', 'running', '2026-12-01T00:00:01Z', '%s', %s, %s);\n", r.bot, r.bot, r.runtimeModel, sqlText(r.launchModel), sqlText(r.launchRev))
	}
	store, _ := testdb.ShadowStore(t, seed)
	return store
}

func stoppedAtDeadline(t *testing.T, store *db.CoreStore) []string {
	t.Helper()
	r := newRig(t, "2026-12-16T15:59:00+08:00", true)
	r.svc.d.ListRunning = func(ctx context.Context) ([]RunningBot, error) {
		return ListRunningBots(ctx, store)
	}
	r.svc.Tick(context.Background())
	out := make([]string, 0, len(r.stopped))
	for _, id := range r.stopped {
		out = append(out, string(id))
	}
	slices.Sort(out)
	return out
}

func ptr(s string) *string { return &s }

func TestTickDecidesFromTheRecordedLaunchModel(t *testing.T) {
	const alias, plan = "muse-ember-1.1-api", "muse-ember-1.1"
	store := storeWithRuns(t, []seedRun{
		{bot: "plan-api-pending", kind: "muse", model: alias, launchModel: ptr(plan), launchRev: ptr(revFor("muse", plan)), runtimeModel: plan},
		{bot: "plan-wonder-pending", kind: "muse", model: "muse-wonder-1.1", launchModel: ptr(plan), launchRev: ptr(revFor("muse", plan)), runtimeModel: plan},
		{bot: "api-plan-pending", kind: "muse", model: plan, launchModel: ptr(alias), launchRev: ptr(revFor("muse", alias)), runtimeModel: plan},
		{bot: "api-unchanged", kind: "muse-claude", model: alias, launchModel: ptr(alias), launchRev: ptr(revFor("muse-claude", alias)), runtimeModel: plan},
	})
	got := stoppedAtDeadline(t, store)
	want := []string{"api-plan-pending", "api-unchanged"}
	if !slices.Equal(got, want) {
		t.Fatalf("stopped %v, want %v", got, want)
	}
}

func TestTickStopsAdoptedPreSplitClaudeMetaRun(t *testing.T) {
	const alias, plan = "muse-ember-1.1-api", "muse-ember-1.1"
	store := storeWithRuns(t, []seedRun{
		{bot: "claude-api-unrecorded", kind: "claude", model: alias, launchRev: ptr(revFor("claude", alias)), runtimeModel: plan},
		{bot: "claude-api-adopted", kind: "claude", model: alias, runtimeModel: plan},
		{bot: "claude-plan", kind: "claude", model: "opus", launchRev: ptr(revFor("claude", "opus")), runtimeModel: "claude-opus-4-8"},
	})
	got := stoppedAtDeadline(t, store)
	want := []string{"claude-api-adopted", "claude-api-unrecorded"}
	if !slices.Equal(got, want) {
		t.Fatalf("stopped %v, want %v", got, want)
	}
}

func TestListRunningBotsReadsLaunchModel(t *testing.T) {
	store := storeWithRuns(t, []seedRun{
		{bot: "a", kind: "muse", model: "muse-ember-1.1", launchModel: ptr(""), runtimeModel: "muse-ember-1.1"},
		{bot: "b", kind: "muse", model: "muse-ember-1.1", runtimeModel: "muse-ember-1.1"},
	})
	bots, err := ListRunningBots(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[ports.BotID]*string{}
	for _, b := range bots {
		seen[b.ID] = b.LaunchModel
	}
	if v := seen["a"]; v == nil || *v != "" {
		t.Fatalf("recorded empty launch model must read back as empty, got %v", v)
	}
	if v, ok := seen["b"]; !ok || v != nil {
		t.Fatalf("unrecorded launch model must read back as NULL, got %v %v", v, ok)
	}
}
