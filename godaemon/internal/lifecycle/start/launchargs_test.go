package start

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
)

func TestRequireCodexModelRefusesAnUnsetModel(t *testing.T) {
	set, blank := "gpt-5.5", "  "
	cases := []struct {
		name string
		bot  db.Bot
		ok   bool
	}{
		{"codex with a model", db.Bot{Kind: "codex", Model: &set}, true},
		{"codex with nil model", db.Bot{Kind: "codex"}, false},
		{"codex with blank model", db.Bot{Kind: "codex", Model: &blank}, false},
		{"claude without model", db.Bot{Kind: "claude"}, true},
		{"agy without model", db.Bot{Kind: "agy"}, true},
	}
	for _, c := range cases {
		err := requireCodexModel(c.bot)
		if (err == nil) != c.ok {
			t.Fatalf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
	}
}

type stubEffortChecker struct{}

func (stubEffortChecker) EffortChecked(_ context.Context, bot db.Bot, _ string) db.Bot { return bot }

type stubModelLister struct{}

func (stubModelLister) ModelsList(_ context.Context, _, _ string, _ *string, _ bool) (map[string]any, error) {
	return map[string]any{}, nil
}

type launchPlanDeps struct{ msg string }

func (launchPlanDeps) InjectedArgs(_ context.Context, _ db.Bot, _ db.Project, _ map[string]string) ([]string, error) {
	return nil, nil
}

func (launchPlanDeps) InstallRestrictedPrompt(_ context.Context, _ db.Bot, _ string, _ string, _ map[string]any) (string, error) {
	return "", nil
}

func (launchPlanDeps) RestrictedLaunchArgs(_ map[string]any, _ string) []string { return nil }

func (launchPlanDeps) OverlayFor(_ context.Context, _ db.Bot) (RuntimeOverlay, error) {
	return RuntimeOverlay{}, nil
}

func (d launchPlanDeps) MuseArgsRefusal(_ db.Bot, _ string, _ []string) string { return d.msg }

func TestStartLaunchArgsRefusesBlockedIdentityModelArg(t *testing.T) {
	s := &Service{}
	bot := db.Bot{Kind: "muse"}
	_, _, _, err := s.StartLaunchArgs(t.Context(), launchPlanDeps{msg: "refused"}, stubModelLister{}, stubEffortChecker{},
		bot, db.Project{Host: "local"}, "local", nil, map[string]any{}, []string{"--model", "muse-wonder-1.0"}, "", setup.AgentMD{}, StagedPersona{})
	if err == nil {
		t.Fatal("a muse plan refusal for identity args must stop the launch args")
	}
}

func TestSetupLauncherDepsMuseArgsRefusal(t *testing.T) {
	d := SetupLauncherDeps{}
	d.PlanFor = func(host, kind string, identity *string) (string, bool) {
		return "Muse Code Everyday Usage", true
	}
	bot := db.Bot{Kind: "muse"}
	if msg := d.MuseArgsRefusal(bot, "local", []string{"--model", "muse-wonder-1.0"}); msg == "" {
		t.Fatal("blocked identity arg must be refused")
	}
	if msg := d.MuseArgsRefusal(bot, "local", []string{"--model", "muse-ember-1.1"}); msg != "" {
		t.Fatalf("allowed identity arg must pass: %q", msg)
	}
}

func (launchPlanDeps) SetCodexProfileEffort(context.Context, db.Bot, db.Project, string) error {
	return nil
}
