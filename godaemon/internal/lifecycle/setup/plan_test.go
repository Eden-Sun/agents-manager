package setup

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestMusePlanBlockedModelRefusedAtPaneBuild(t *testing.T) {
	h := newHarness(t, "")
	h.PlanFor = func(host, kind string, identity *string) (string, bool) {
		return "Muse Code Everyday Usage", true
	}
	bot := testBot("muse")
	bot.Model = ptr("muse-wonder-1.0")
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run-1", "proj-alfa", nil); err == nil || !strings.Contains(err.Error(), "目前方案（Muse Code Everyday Usage）不能用 muse-wonder-1.0") {
		t.Fatalf("a blocked model must be refused at pane build: %v", err)
	}
	bot.Model = ptr("muse-ember-1.1")
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run-1", "proj-alfa", nil); err != nil {
		t.Fatalf("the allowed model must build its pane: %v", err)
	}
	h.PlanFor = nil
	bot.Model = ptr("muse-wonder-1.0")
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run-1", "proj-alfa", nil); err != nil {
		t.Fatalf("without a plan reading the model must build its pane: %v", err)
	}
}

func TestMuseNoModelRefusedAtPaneBuildWhenCachedDefaultBlocked(t *testing.T) {
	h := newHarness(t, "")
	h.PlanFor = func(host, kind string, identity *string) (string, bool) {
		return "Muse Code Everyday Usage", true
	}
	bot := testBot("muse")
	bot.Model = nil
	blocked := func(list any, found bool) {
		h.CachedModels = func(string, string, *string) (any, bool) { return list, found }
	}
	blocked(map[string]any{"models": []map[string]any{{"id": "muse-wonder-1.0", "is_default": true}}}, true)
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run-1", "proj-alfa", nil); err == nil || !strings.Contains(err.Error(), "不能用預設模型 muse-wonder-1.0") {
		t.Fatalf("a blocked cached default must be refused at pane build: %v", err)
	}
	blocked(map[string]any{"models": []map[string]any{{"id": "muse-ember-1.1", "is_default": true}}}, true)
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run-1", "proj-alfa", nil); err != nil {
		t.Fatalf("an allowed cached default must build its pane: %v", err)
	}
	blocked(nil, false)
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run-1", "proj-alfa", nil); err != nil {
		t.Fatalf("no cached list must start as today: %v", err)
	}
	blocked(map[string]any{"models": []map[string]any{{"id": "muse-wonder-1.0"}}}, true)
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run-1", "proj-alfa", nil); err != nil {
		t.Fatalf("no default row must start as today: %v", err)
	}
}

func TestMuseArgsModelOverrideCheckedAtPaneBuild(t *testing.T) {
	h := newHarness(t, "")
	h.PlanFor = func(host, kind string, identity *string) (string, bool) {
		return "Muse Code Everyday Usage", true
	}
	h.CachedModels = func(string, string, *string) (any, bool) {
		return map[string]any{"models": []map[string]any{{"id": "muse-wonder-1.0", "is_default": true}}}, true
	}
	bot := testBot("muse")
	bot.Model = nil
	bot.ArgsJSON = `["--model","muse-wonder-1.0"]`
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run-1", "proj-alfa", nil); err == nil || !strings.Contains(err.Error(), "不能用 muse-wonder-1.0") {
		t.Fatalf("a blocked --model in args must be refused at pane build: %v", err)
	}
	bot.ArgsJSON = `["--model=muse-ember-1.1"]`
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run-1", "proj-alfa", nil); err != nil {
		t.Fatalf("an allowed --model in args wins over the blocked cached default: %v", err)
	}
	bot.Model = ptr("muse-ember-1.1")
	bot.ArgsJSON = `["-m","muse-wonder-1.0"]`
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run-1", "proj-alfa", nil); err == nil || !strings.Contains(err.Error(), "不能用 muse-wonder-1.0") {
		t.Fatalf("a blocked --model in args must be refused even with an allowed configured model: %v", err)
	}
}

func TestMuseIdentityArgsModelOverrideCheckedAtPaneBuild(t *testing.T) {
	h := newHarness(t, "")
	h.PlanFor = func(host, kind string, identity *string) (string, bool) {
		return "Muse Code Everyday Usage", true
	}
	h.CachedModels = func(string, string, *string) (any, bool) {
		return map[string]any{"models": []map[string]any{{"id": "muse-wonder-1.0", "is_default": true}}}, true
	}
	bot := testBot("muse")
	bot.Model = nil
	bot.ArgsJSON = `[]`
	bot.Identity = ptr("mu1")
	h.Identities = func(_ context.Context, _ string) []tools.Identity {
		return []tools.Identity{{Name: "mu1", Kind: "muse", Args: []string{"--model", "muse-ember-1.1"}}}
	}
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run-1", "proj-alfa", nil); err != nil {
		t.Fatalf("an allowed --model in identity args must win over the blocked cached default, matching restart preflight: %v", err)
	}
	h.Identities = func(_ context.Context, _ string) []tools.Identity {
		return []tools.Identity{{Name: "mu1", Kind: "muse", Args: []string{"--model", "muse-wonder-1.0"}}}
	}
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run-1", "proj-alfa", nil); err == nil || !strings.Contains(err.Error(), "不能用 muse-wonder-1.0") {
		t.Fatalf("a blocked --model in identity args must be refused at pane build: %v", err)
	}
}
