package start

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimeoverlay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
)

var codexLegacyConfigKeys = map[string]bool{
	"allow_login_shell":                  true,
	"developer_instructions":             true,
	"features.instant_interrupt":         true,
	"model_auto_compact_token_limit":     true,
	"model_reasoning_effort":             true,
	"notify":                             true,
	"project_doc_max_bytes":              true,
	"sandbox_mode":                       true,
	"service_tier":                       true,
	"suppress_unstable_features_warning": true,
	"tui.show_tooltips":                  true,
}

func codexConfigKeys(t *testing.T, args []string) []string {
	t.Helper()
	var keys []string
	for i := 0; i < len(args); i++ {
		if args[i] != "-c" && args[i] != "--config" {
			continue
		}
		if i+1 >= len(args) {
			t.Fatalf("dangling %s in %q", args[i], args)
		}
		i++
		key, _, ok := strings.Cut(args[i], "=")
		if !ok || strings.TrimSpace(key) == "" {
			t.Fatalf("codex -c override %q is not key=value", args[i])
		}
		keys = append(keys, strings.TrimSpace(key))
	}
	return keys
}

func TestCodexConfigOverridesStayInTheLegacyVocabulary(t *testing.T) {
	model, effort, persona := "gpt-5.5", "High", "AG Man rules"
	bot := db.Bot{ID: "b1", Name: "coder", Kind: "codex", Model: &model, Effort: &effort, Fast: 1}
	tokens := runtimepolicy.ContextMin
	overlay := runtimeoverlay.Build(bot, runtimepolicy.Effective{ContextTokens: &tokens}, runtimeoverlay.Explicit)
	if len(overlay.Args) == 0 {
		t.Fatal("codex overlay produced no context override")
	}
	var argv []string
	argv = append(argv, codexPaneGuardArgs("codex")...)
	argv = append(argv, codexInstantInterruptArgs(true, false)...)
	argv = append(argv, setup.PermissionArgs("codex", false, false)...)
	argv = append(argv, setup.ModelArgs(bot)...)
	argv = append(argv, setup.PersonaArgsCLIDocs(bot, "coder", &persona, nil, true)...)
	argv = append(argv, overlay.Args...)
	seen := map[string]bool{}
	for _, key := range codexConfigKeys(t, argv) {
		if !codexLegacyConfigKeys[key] {
			t.Errorf("codex -c %s is outside the frozen legacy vocabulary of codex 0.175.0 (codex-rs/utils/cli/src/legacy_fields.rs); codex >= 0.175 rejects it, use a dedicated flag or config.toml", key)
		}
		seen[key] = true
	}
	for _, key := range []string{"tui.show_tooltips", "allow_login_shell", "features.instant_interrupt", "sandbox_mode", "model_reasoning_effort", "service_tier", "developer_instructions", "project_doc_max_bytes", "model_auto_compact_token_limit"} {
		if !seen[key] {
			t.Errorf("expected the codex launch argv to carry -c %s, got %q", key, argv)
		}
	}
}

func TestCodexSessionArgsAvoidRemovedCloudAndApplyCommands(t *testing.T) {
	resume, why := resumeArgsByKind("codex", "019a-session")
	if why != "" {
		t.Fatal(why)
	}
	fork, why := ForkArgsByKind("codex", "019a-session")
	if why != "" {
		t.Fatal(why)
	}
	for _, args := range [][]string{resume, fork, codexPaneGuardArgs("codex")} {
		for _, a := range args {
			switch a {
			case "cloud", "cloud-tasks", "apply", "a":
				t.Fatalf("codex argv %q uses %q, which codex 0.175.0 removed", args, a)
			}
		}
	}
}
