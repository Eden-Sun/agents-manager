package spawnwire

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

func (g *rig) turnFixture(bot, run string) runtime.FullKey {
	g.t.Helper()
	g.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES(?,?,?)", "c-"+bot, bot, db.Now())
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,prompt_text,created_at) VALUES(?,?,?,'web','in_flight','pending','fixture',?)", "t-"+bot, "c-"+bot, run, db.Now())
	g.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'user','fixture','web',?)", "m-"+bot, "c-"+bot, "t-"+bot, db.Now())
	return runtime.FullKey{BotID: bot, RunID: run, TurnID: "t-" + bot}
}

func (g *rig) plan(key runtime.FullKey, native bool) runtime.TurnPlan {
	g.t.Helper()
	plan, err := g.ports.Plan(context.Background(), key, native)
	if err != nil {
		g.t.Fatal(err)
	}
	return plan
}

func TestNewRequiresEveryDependencyExceptProgressAndHooks(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	full := g.ports.d
	for name, clear := range map[string]func(*Deps){
		"Runtime": func(d *Deps) { d.Runtime = nil }, "Store": func(d *Deps) { d.Store = nil }, "Config": func(d *Deps) { d.Config = nil },
		"ReadKey": func(d *Deps) { d.ReadKey = nil }, "HTTP": func(d *Deps) { d.HTTP = nil }, "Clock": func(d *Deps) { d.Clock = nil },
		"Tools": func(d *Deps) { d.Tools = nil }, "SystemText": func(d *Deps) { d.SystemText = nil }, "WebAccess": func(d *Deps) { d.WebAccess = nil },
		"ReadAttachment": func(d *Deps) { d.ReadAttachment = nil }, "Events": func(d *Deps) { d.Events = nil },
	} {
		d := full
		clear(&d)
		if p, err := New(d); err == nil || p != nil {
			t.Fatal(name, "is required")
		}
	}
	d := full
	d.Progress, d.Hooks = nil, Hooks{}
	if p, err := New(d); err != nil || p == nil || p.Events() != d.Events || p.Clock() != d.Clock || p.Progress() != nil {
		t.Fatal(err)
	}
}

func TestPlanRefusesEveryBrokenOwnershipLink(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]string{
		"deleted bot":         "UPDATE bots SET deleted_at='2026-01-01T00:00:00.000Z' WHERE id='api'",
		"cli bot":             "UPDATE bots SET kind='claude' WHERE id='api'",
		"deleted project":     "UPDATE projects SET deleted_at='2026-01-01T00:00:00.000Z'",
		"handed-off project":  "UPDATE projects SET handed_off_to='elsewhere'",
		"exited run":          "UPDATE runs SET state='exited' WHERE id='run-api'",
		"run of another bot":  "UPDATE runs SET state='exited' WHERE id='run-other'; UPDATE runs SET bot_id='other' WHERE id='run-api'",
		"blank prompt":        "UPDATE turns SET prompt_text='   ' WHERE id='t-api'",
		"turn of another run": "UPDATE turns SET run_id='run-other' WHERE id='t-api'",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			key := g.turnFixture("api", g.startBot("api"))
			g.startBot("other")
			g.exec(change)
			if _, err := g.ports.Plan(context.Background(), key, false); !errors.Is(err, stop.APIIdentityMismatch) {
				t.Fatal(err)
			}
		})
	}
}

func TestPlanDefersConfigurationToolAndAttachmentFailures(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		setup func(*rig)
	}{
		"no effort": {func(g *rig) { g.exec("UPDATE bots SET effort=NULL WHERE id='api'") }},
		"tools fail": {func(g *rig) {
			g.ports.d.Tools = func(context.Context, db.Bot, db.Project, config.APIBotLimits) (runner.Tools, error) {
				return nil, errors.New("x")
			}
		}},
		"no tools": {func(g *rig) {
			g.ports.d.Tools = func(context.Context, db.Bot, db.Project, config.APIBotLimits) (runner.Tools, error) { return nil, nil }
		}},
		"config unreadable": {func(g *rig) {
			g.ports.d.Config = func(context.Context) (config.Config, error) { return config.Config{}, errors.New("x") }
		}},
		"invalid effort":        {func(g *rig) { g.exec("UPDATE bots SET effort='bogus' WHERE id='api'") }},
		"attachment unreadable": {func(g *rig) { g.exec(`UPDATE messages SET attachments_json='[{"id":"a1"}]' WHERE id='m-api'`) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			key := g.turnFixture("api", g.startBot("api"))
			c.setup(g)
			if plan := g.plan(key, false); !errors.Is(plan.Deferred, stop.APIUpstream) {
				t.Fatal(plan.Deferred)
			}
			if err := g.ports.AdmitNativeDelivery(context.Background(), key); !errors.Is(err, stop.APIUnconfirmed) {
				t.Fatal("a deferred plan records no owner", err)
			}
		})
	}
}

func TestPlanCarriesModelLimitsQueueClassAndAttachments(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	key := g.turnFixture("api", g.startBot("api"))
	g.exec("UPDATE bots SET model='claude-fable-5-2', name='bot-name' WHERE id='api'")
	g.exec("UPDATE runs SET agent_name='run-agent' WHERE id='run-api'")
	g.exec(`UPDATE messages SET attachments_json='[{"id":"a1"}]' WHERE id='m-api'`)
	cfg := *g.cfg.Load()
	cfg.ClaudeAPI.APIBot.MaxRequestsPerHour = 7
	g.cfg.Store(&cfg)
	var agent string
	g.ports.d.SystemText = func(_ context.Context, _ db.Bot, _ db.Project, name string) string { agent = name; return "s" }
	g.ports.d.ReadAttachment = func(_ context.Context, id string) (string, []byte, error) { return "image/png", []byte(id), nil }
	plan := g.plan(key, false)
	if plan.Deferred != nil || plan.Model != "claude-fable-5-2" || agent != "run-agent" || plan.Limits.MaxRequestsPerHour != 0 {
		t.Fatal(plan.Deferred, plan.Model, agent, plan.Limits.MaxRequestsPerHour)
	}
	if len(plan.Attachments) != 1 || plan.Attachments[0].MIME != "image/png" || string(plan.Attachments[0].Bytes) != "a1" {
		t.Fatal(plan.Attachments)
	}
	if file := plan.HTTP.Key.(runtime.ConfigKeySource).KeyFile(context.Background()); file != g.keyFile {
		t.Fatal(file)
	}
	g.exec("UPDATE turns SET queue_class='relay' WHERE id='t-api'")
	g.exec("UPDATE runs SET agent_name=NULL WHERE id='run-api'")
	g.exec(`UPDATE messages SET attachments_json='not json' WHERE id='m-api'`)
	plan = g.plan(key, false)
	if plan.Limits.MaxRequestsPerHour != 7 || agent != "bot-name" || len(plan.Attachments) != 0 {
		t.Fatal(plan.Limits.MaxRequestsPerHour, agent, plan.Attachments)
	}
}

func TestPlanForAnOpenAIBotUsesItsOwnSettingsAndNeverReadsAttachments(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	key := g.turnFixture("api", g.startBot("api"))
	g.exec("UPDATE bots SET kind=? WHERE id='api'", kinds.OpenAIAPI)
	g.exec(`UPDATE messages SET attachments_json='[{"id":"a1"},{"id":"a2"}]' WHERE id='m-api'`)
	if plan := g.plan(key, false); !errors.Is(plan.Deferred, stop.APIUpstream) {
		t.Fatal("a disabled OpenAI section defers", plan.Deferred)
	}
	cost := uint64(5_000_000)
	cfg := *g.cfg.Load()
	cfg.OpenAIAPI.Enabled, cfg.OpenAIAPI.KeyFile, cfg.OpenAIAPI.APIBot = true, g.keyFile+"-openai", config.DefaultOpenAIAPIBotCfg()
	cfg.OpenAIAPI.APIBot.MaxTurnCostMicrousd = &cost
	g.cfg.Store(&cfg)
	read := 0
	g.ports.d.ReadAttachment = func(context.Context, string) (string, []byte, error) { read++; return "", nil, nil }
	plan := g.plan(key, false)
	if plan.Deferred != nil || !plan.OpenAI || len(plan.Attachments) != 2 || read != 0 {
		t.Fatal(plan.Deferred, plan.OpenAI, len(plan.Attachments), read)
	}
	if file := plan.HTTP.Key.(runtime.ConfigKeySource).KeyFile(context.Background()); file != g.keyFile+"-openai" {
		t.Fatal(file)
	}
	g.exec("UPDATE bots SET model='not-a-model' WHERE id='api'")
	if plan := g.plan(key, true); plan.Deferred != nil || plan.SystemText != "" || plan.NewProvider == nil {
		t.Fatal("a native plan whose provider cannot be built still returns, without system text, so spawn fails the pending turn", plan.Deferred)
	}
	if plan := g.plan(key, false); plan.SystemText != "fixture system" {
		t.Fatal("a non-native plan builds the provider lazily")
	}
}

func TestFailPendingTurnRecordsTheProviderReasonOnce(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	key := g.turnFixture("api", g.startBot("api"))
	_ = g.ports.FailPendingTurn(context.Background(), key, &runner.ProviderInitError{Reason: "unsupported_model"})
	if got := g.text("SELECT status||'|'||start_error FROM turns WHERE id=?", key.TurnID); got != "failed|api_provider_init_failed:unsupported_model" || g.events.turns.Load() != 1 {
		t.Fatal(got, g.events.turns.Load())
	}
	_ = g.ports.FailPendingTurn(context.Background(), key, errors.New("other"))
	if g.events.turns.Load() != 1 {
		t.Fatal("a turn that is no longer pending emits nothing")
	}
	other := g.turnFixture("b", g.startBot("b"))
	_ = g.ports.FailPendingTurn(context.Background(), other, errors.New("other"))
	if got := g.text("SELECT start_error FROM turns WHERE id=?", other.TurnID); got != "api_provider_init_failed:init_error" {
		t.Fatal(got)
	}
}

func TestAdmitNativeDeliveryNeedsThePlannedOwnerAndAPendingTurn(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	key := g.turnFixture("api", g.startBot("api"))
	g.plan(key, true)
	g.exec("UPDATE turns SET delivery='ok' WHERE id=?", key.TurnID)
	if err := g.ports.AdmitNativeDelivery(context.Background(), key); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatal("an already-admitted turn is not admitted twice", err)
	}
	g.exec("UPDATE turns SET delivery='pending' WHERE id=?", key.TurnID)
	if err := g.ports.AdmitNativeDelivery(context.Background(), key); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatal("the planned owner is consumed by the first attempt", err)
	}
	g.plan(key, true)
	if err := g.ports.AdmitNativeDelivery(context.Background(), key); err != nil || g.text("SELECT delivery FROM turns WHERE id=?", key.TurnID) != "ok" {
		t.Fatal(err)
	}
}

func TestPromptAPIMapsEveryRuntimeErrorKind(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.startBot("api")
	if _, err := g.prompt("missing", "fixture", "c1"); !isUnconfirmed(err) {
		t.Fatal(err)
	}
	g.window.held.Store(true)
	_, err := g.prompt("api", "fixture", "c2")
	if !isUnconfirmed(err) {
		t.Fatal(err)
	}
}
